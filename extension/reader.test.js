const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { test } = require("node:test");
const { runInThisContext } = require("node:vm");

const parse = runInThisContext(readFileSync(__dirname + "/reader.js", "utf8") + "\nreadCredits");
const read = (url, text) => parse(url, text, Date.parse("2027-05-15T00:00:00Z"));
const openai = "https://platform.openai.com/settings/organization/billing/credit-grants";
const claude = "https://platform.claude.com/spending/billing";
const benefits = "https://me.developers.google.com/benefits?authuser=2";
const cloud = "https://console.cloud.google.com/billing/example/credits/all";

test("OpenAI counts available rows, ignoring the spent total and inactive grants", () => {
  const page = `Credit Grants USD
    $75.27 / $100.00
    Received State Balance Expires
    Mar 4, 2028\tAvailable\t$24.73  / $30.00\tApr 04, 2028
    Feb 4, 2028\tInactive\t$0.00 / $70.00\t-`;
  assert.deepEqual(read(openai, page), {
    provider: "codex", currency: "USD", remaining: 24.73, granted: 30,
    issued: "2028-03-04", expires: "2028-04-04",
  });
  assert.equal(read(openai, page.replace("Available", "Inactive")), null);
});

test("Claude keeps subscription grants separate from the prepaid total and spent grants", () => {
  const page = `Credit balance $21.00
    Promotional credits
    Remaining balance Status Expires on Date granted
    API credit (Max) $0.00 of $50.00 Used Mar 2, 2028, 3:00 AM GMT+3 Feb 2, 2028
    API credit (Max) $11.00 of  $50.00 Active Apr 2, 2028, 6:47 PM GMT+5:30 Mar 2, 2028
    Purchased $10.00 of $15.00 Active Jul 3, 2028 Apr 3, 2027`;
  assert.deepEqual(read(claude, page), {
    provider: "claude", currency: "USD", remaining: 11, granted: 50,
    issued: "2028-03-02", expires: "2028-04-02T18:47:00+05:30",
  });
  assert.equal(read(claude, page.replace("$11.00", "$0.00")).remaining, 0);
});

test("subscription settings supply renewal separately from the grant expiry", () => {
  assert.deepEqual(read("https://chatgpt.com/settings/billing", "ChatGPT Pro Your plan auto-renews on Apr 9, 2028"), {
    provider: "codex", renews: "2028-04-09",
  });
  const settings = "API credits\nMonthly credit\n$50\nNext credit\nMay 1, 2028";
  assert.deepEqual(read("https://claude.ai/new#settings/billing", settings), { provider: "claude", renews: "2028-05-01" });
  assert.equal(read("https://claude.ai/new", settings), null);
});

test("Google handles explicit zero and annual expiration without inventing a monthly date", () => {
  const card = `₺1,234.56 monthly Gen AI & Cloud credits
    EXPIRING ON: AUG 3, 2028
    Billing account
    Remaining balance: ₺0
    Monthly Google Skills credits`;
  assert.deepEqual(read(benefits, card), {
    provider: "antigravity", currency: "TRY", remaining: 0, granted: 1234.56, expires: "2028-08-03",
  });
  assert.equal(read(benefits, card.replace("₺0", "Unavailable")), null);
  assert.equal(read(benefits, "Monthly Google Skills credits\nRemaining balance: ₺0"), null);
  assert.equal(read("https://example.org/benefits", card), null);
});

test("Cloud Billing combines overlapping monthly credits and selects the first expiry", () => {
  const rows = `Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY
    Available 20% $4.10 $20.00 One-time
    March 3, 2027 March 3, 2028
    Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY
    Available 50% $10.20 $20.00 One-time
    April 3, 2027 April 3, 2028
    Other promotion Available 100% $20.00 $20.00`;
  assert.deepEqual(read(cloud, rows), {
    provider: "antigravity", currency: "USD", remaining: 14.3, granted: 40, expires: "2028-03-03",
  });
  assert.equal(read(cloud, "Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY Used Danger 0% ₺0.00 ₺1,000.00 One-time May 2, 2027 May 2, 2028").remaining, 0);
});

test("only recognized HTTPS billing routes are eligible for a read", () => {
  assert.equal(providerFor("https://chatgpt.com/#settings/Billing"), "codex");
  assert.equal(providerFor("https://claude.ai/settings/billing/"), "claude");
  assert.equal(providerFor("https://console.cloud.google.com/billing/credits?project=example"), "antigravity");
  assert.equal(providerFor("https://chatgpt.com/c/example#settings/billing"), null);
  assert.equal(providerFor("https://claude.ai.example.org/settings/billing"), null);
  assert.equal(providerFor(benefits.replace("https:", "http:")), null);
  assert.equal(providerFor(undefined), null);
});

test("Claude handles midnight UTC and rejects unrelated or expired balances", () => {
  const page = "API credit (Ultra) $7 of $15 Jun 5, 2028, 12:00 AM UTC May 5, 2028";
  assert.equal(read(claude, page).expires, "2028-06-05T00:00:00+00:00");
  assert.equal(read(claude, page.replace("$15", "$15 Expired")), null);
  assert.equal(read(claude, page.replace("API credit (Ultra)", "Partner grant")), null);
});

test("incomplete billing data must never look like an exhausted grant", () => {
  assert.equal(read(openai, "Credit Grants USD $12 / $12"), null);
  assert.equal(read(benefits, "₺1,345.90 monthly Gen AI & Cloud credits Remaining balance: ₺0,50"), null);
  assert.equal(read(cloud, "Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY Used Danger 0%"), null);
  assert.equal(read("https://claude.ai/settings/billing", "Next credit Feb 31, 2028"), null);
});

test("a row missing dates cannot borrow them from a different credit type", () => {
  assert.equal(read(claude, "API credit (Max) $2 of $10 Partner $4 of $5 Jul 5, 2028 Jun 5, 2028"), null);
  assert.equal(read(cloud, "Google Developer Program premium benefit - CREDIT_TYPE_MONTHLY Used 0% $0 $25 Other grant Available 100% $1 $1 Jun 5, 2028 Jul 5, 2028"), null);
});

test("adjacent grants cannot supply a missing balance or expiry", () => {
  assert.equal(read(benefits, "$25 monthly Gen AI & Cloud credits Not applied $75 monthly Google Skills credits Remaining balance: $0"), null);
  const grants = "Jan 12, 2028 Available $8 / $12 Jan 11, 2028 Available $33 / $45 Apr 11, 2028";
  assert.equal(read(openai, grants).remaining, 41);
  const promotions = "API credit (Max) $7 of $15 Feb 5, 2020 Jan 5, 2020 API credit (Max) $3 of $15 Jun 5, 2028 May 5, 2028";
  assert.equal(read(claude, promotions).remaining, 3);
});

test("the earliest expiry compares instants across time zones", () => {
  const grants = "API credit (Max) $5 of $15 May 8, 2028, 3:00 PM UTC Apr 8, 2028 API credit (Max) $6 of $15 May 8, 2028, 6:47 PM GMT+5:30 Apr 8, 2028";
  assert.equal(read(claude, grants).expires, "2028-05-08T18:47:00+05:30");
  assert.equal(parse(claude, grants, Date.parse("2028-05-08T13:17:00Z")).remaining, 5);
});
