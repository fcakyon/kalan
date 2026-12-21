// Both the popup and the isolated page reader use the same route list.
function providerFor(url) {
  if (!URL.canParse(url)) return null;
  const { protocol, host, pathname, hash } = new URL(url);
  if (protocol !== "https:") return null;
  const page = host + pathname.replace(/\/$/, "");
  const billing = hash.toLowerCase() === "#settings/billing";
  if (page === "platform.openai.com/settings/organization/billing/credit-grants"
      || page === "chatgpt.com/settings/billing" || (page === "chatgpt.com" && billing)) return "codex";
  if (page === "platform.claude.com/spending/billing" || page === "claude.ai/settings/billing"
      || (page === "claude.ai/new" && billing)) return "claude";
  if (page === "me.developers.google.com/benefits"
      || /^console\.cloud\.google\.com\/billing\/(?:[^/]+\/)?credits(?:\/all)?$/.test(page)) return "antigravity";
  return null;
}

function readCredits(url, text, now = Date.now()) {
  const provider = providerFor(url);
  if (!provider) return null;
  const { host } = new URL(url);
  const body = text.replace(/\s+/g, " ");
  const day = /(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]* \d{1,2}, \d{4}/.source;
  const amount = /([$₺€£]) *(\d+(?:,\d{3})*(?:\.\d{1,2})?)(?![\d.,])/.source;
  const currencies = { $: "USD", "₺": "TRY", "€": "EUR", "£": "GBP" };

  function date(value) {
    const parsed = new Date(value + " UTC");
    if (!Number.isFinite(parsed.valueOf()) || parsed.getUTCDate() !== Number(value.match(/\d+/)[0])) return null;
    return parsed.toISOString().slice(0, 10);
  }

  function renewal(label) {
    const match = body.match(new RegExp(label + " (" + day + ")", "i"));
    const renews = match && date(match[1]);
    return renews ? { provider, renews } : null;
  }

  function balance(symbol, left, totalSymbol, total) {
    if (symbol !== totalSymbol) return null;
    return {
      currency: currencies[symbol],
      remaining: Number(left.replaceAll(",", "")),
      granted: Number(total.replaceAll(",", "")),
    };
  }

  // A date without a time includes the entire local calendar day.
  function expiryTime(value) {
    return Date.parse(value.length === 10 ? value + "T23:59:59.999" : value);
  }

  const rows = [];
  function summarize() {
    const current = rows.filter(row => !row.expires || expiryTime(row.expires) > now);
    if (!current.length) return null;
    const available = current.filter(row => row.remaining > 0);
    if (!available.length) return { provider, ...current.sort((a, b) => b.issued.localeCompare(a.issued))[0] };
    const { currency, issued } = available[0];
    if (!available.every(row => row.currency === currency)) return null;
    const sum = key => available.reduce((n, row) => n + Math.round(row[key] * 100), 0) / 100;
    const result = { provider, currency, remaining: sum("remaining"), granted: sum("granted") };
    if (available.every(row => row.issued === issued)) result.issued = issued;
    const expires = available.map(row => row.expires).filter(Boolean).sort((a, b) => expiryTime(a) - expiryTime(b))[0];
    if (expires) result.expires = expires;
    return result;
  }

  if (host === "chatgpt.com") return renewal("Your plan auto-renews on");
  if (host === "claude.ai") return renewal("Next credit");

  if (host === "platform.openai.com") {
    const row = new RegExp(`(${day}) Available ${amount} */ *${amount}(?: (${day})(?! (?:Available|Inactive|Expired|Used)))?`, "gi");
    for (const [, start, unit, left, other, total, end] of body.matchAll(row)) {
      const values = balance(unit, left, other, total);
      const issued = date(start);
      const expires = end && date(end);
      if (values && issued && (!end || expires)) rows.push({ ...values, issued, ...(expires && { expires }) });
    }
    return summarize();
  }

  if (host === "platform.claude.com") {
    const grant = new RegExp(`^ *${amount} of ${amount}`, "i");
    const time = /(?:, (\d{1,2}):(\d{2}) (AM|PM) (?:GMT|UTC)(?:([+-])(\d{1,2})(?::(\d{2}))?)?)?/.source;
    const dates = new RegExp(`(${day})${time} (${day})`, "i");
    for (const row of body.split(/API credit \([^)]+\)/i).slice(1)) {
      const values = row.match(grant);
      const period = row.match(dates);
      if (!values || !period || /\bExpired\b|[$₺€£]/i.test(row.slice(values[0].length, period.index))) continue;
      const credit = balance(...values.slice(1));
      const [, end, hour, minute, meridiem, sign = "+", offset = "00", fraction = "00", start] = period;
      const issued = date(start);
      let expires = date(end);
      if (!credit || !issued || !expires) continue;
      if (hour) {
        const h = Number(hour) % 12 + (meridiem.toUpperCase() === "PM" ? 12 : 0);
        expires += `T${String(h).padStart(2, "0")}:${minute}:00${sign}${offset.padStart(2, "0")}:${fraction}`;
      }
      rows.push({ ...credit, issued, expires });
    }
    return summarize();
  }

  if (host === "me.developers.google.com") {
    const card = body.match(new RegExp(`${amount} monthly Gen AI & Cloud credits ([^$₺€£]*?)Remaining balance: *${amount}`, "i"));
    if (!card) return null;
    const [, unit, total, details, other, left] = card;
    if (/Not applied|Google Skills|monthly .*credits/i.test(details)) return null;
    const values = balance(other, left, unit, total);
    if (!values) return null;
    const expiry = details.match(new RegExp(`EXPIRING ON: *(${day})`, "i"));
    const expires = expiry && date(expiry[1]);
    if (expiry && (!expires || expiryTime(expires) <= now)) return null;
    return { provider, ...values, ...(expires && { expires }) };
  }

  if (host === "console.cloud.google.com") {
    const grant = new RegExp(`^ (?:Available|Used) (?:Danger )?[\\d.]+% ${amount} ${amount}`, "i");
    const dates = new RegExp(`(${day}) (${day})`, "i");
    for (const row of body.split(/Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY/i).slice(1)) {
      const values = row.match(grant);
      const period = row.match(dates);
      if (!values || !period || /[$₺€£]/.test(row.slice(values[0].length, period.index))) continue;
      const credit = balance(...values.slice(1));
      const issued = date(period[1]);
      const expires = date(period[2]);
      if (credit && issued && expires) rows.push({ ...credit, issued, expires });
    }
    return summarize();
  }
  return null;
}
