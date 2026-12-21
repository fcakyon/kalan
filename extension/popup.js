const form = document.querySelector("form");
const profile = document.querySelector("input");
const statusLine = document.querySelector("#status");
const setup = document.querySelector("section");
const names = { codex: "OpenAI", claude: "Claude", antigravity: "Google Developer" };

async function preview() {
  const [[tab], saved] = await Promise.all([
    chrome.tabs.query({ active: true, currentWindow: true }),
    chrome.storage.local.get("profile"),
  ]);
  if (!tab?.url || !providerFor(tab.url)) {
    statusLine.textContent = "Open OpenAI credit grants, Claude billing or Google Developer benefits, then click Kalan.";
    return;
  }
  const target = { tabId: tab.id };
  const [loaded] = await chrome.scripting.executeScript({ target, files: ["reader.js"] });
  const [{ result }] = await chrome.scripting.executeScript({
    target: { tabId: tab.id, documentIds: [loaded.documentId] },
    func: () => providerFor(location.href) && readCredits(location.href, document.body.innerText),
  });
  if (!result) {
    statusLine.textContent = "No credit details found. Check the signed-in account and wait for the English billing page to load.";
    return;
  }
  const summary = result.renews
    ? (result.provider === "codex" ? "Plan renews " : "Next credit ") + result.renews
    : result.currency + " " + result.remaining + " of " + result.granted + " left";
  statusLine.textContent = names[result.provider] + " · " + summary;
  profile.value = saved.profile || profile.defaultValue;
  form.hidden = false;
  form.onsubmit = async event => {
    event.preventDefault();
    const selected = profile.value;
    await chrome.storage.local.set({ profile: selected });
    setup.hidden = true;
    try {
      const reply = await chrome.runtime.sendNativeMessage("com.fcakyon.kalan", { ...result, profile: selected });
      if (!reply.ok) {
        statusLine.textContent = reply.error;
        return;
      }
    } catch {
      setup.querySelector("code").textContent = "kalan connect " + chrome.runtime.id;
      setup.hidden = false;
      return;
    }
    statusLine.textContent = summary + " · Saved to " + selected;
    form.hidden = true;
  };
}

preview().catch(() => {
  statusLine.textContent = "Reopen Kalan after the billing page loads.";
});
