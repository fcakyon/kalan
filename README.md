<p align="center"><img src="docs/assets/kalan.svg" width="68" alt=""></p>
<h1 align="center">Kalan</h1>
<p align="center">See what’s left on Codex, Claude and Antigravity.</p>

![Animated terminal preview of Kalan showing sample quota windows, reset times and credit balances](docs/assets/terminal.svg)

## Run

From this checkout with Go 1.26 or newer, run `go install ./cmd/kalan`. The binary runs on macOS, Linux and Windows without Node, a browser extension, a debug port or CodexBar.

```sh
kalan               # signed-in provider CLIs and subscription API credits
kalan --json claude # one provider, including model-specific limits
kalan --credits     # subscription API credits only (cached for 5m)
kalan --refresh     # bypass cached credits and read browsers now
kalan --demo        # try it offline
```

Kalan asks `codex`, `claude` and `agy` for usage in parallel. Each bar shows what’s left. The tick marks even spending over a quota window or dated grant. **+10pp** means you have ten percentage points more than that pace would leave.

<a id="add-api-credits"></a>
## Subscription API credits

Kalan reads signed-in browser sessions in read-only mode to fetch subscription API credits for all three platforms. No Chrome extension and no remote debugging port are needed.

| Provider | Browser source | Endpoint | Timing |
| --- | --- | --- | --- |
| OpenAI | `platform.openai.com` local storage (`oai-auth:onboard`) and `chatgpt.com` cookies | `/v1/dashboard/onboarding/login`, `/v1/dashboard/billing/credit_grants` | ChatGPT plan renewal (`/backend-api/subscriptions`) |
| Claude | `platform.claude.com` and `claude.ai` cookies (`sessionKey`) | `/api/organizations/{id}/prepaid/credits` | Next credit (`/subscription_details`) |
| Google Developer | `me.developers.google.com` and `google.com` cookies | `batchexecute` (`Ro0AYc`) | Annual benefit expiry only |

Results are cached for 5 minutes per profile (1 minute after transient errors). Pass `--refresh` to read browsers immediately. Balances show their age, and an explicit zero means the provider reported zero. Plan renewals and grant expirations stay separate. Google’s annual expiration doesn’t tell us the next monthly grant date.

On macOS, reading Safari or Chromium browser profiles requires Full Disk Access for the calling terminal or host app, and decrypting Chromium cookies uses the browser's Safe Storage item in Keychain. Kalan only reads cookies and local storage from disposable copies and never rotates, refreshes, logs or saves browser credentials. Access denials are not cached so another caller with permission can read right away.

<details>
<summary>Profiles, privacy and the Go API</summary>

`kalan --profile work` selects a separate local cache (1-40 lowercase letters, digits, underscores or hyphens) and filters Chromium profiles by directory or display name case-insensitively. The default profile scans all discovered browser profiles. Sign in to the matching account in each provider CLI separately.

If you installed the earlier Chrome extension, you can remove it in `chrome://extensions` and delete the `com.fcakyon.kalan.json` native messaging host file.

Only normalized amounts, currency, dates and cache metadata are written to disk under your user config directory. No cookies, JWTs, session keys or page text are saved.

Go callers can import `github.com/fcakyon/kalan` and call `ReadLimits(ctx, provider)`, `ReadCredits(ctx, profile, provider, time.Now())` and `RefreshCredits(ctx, profile, provider, time.Now())`. JSON reports include reset timestamps when supplied. A missing balance omits `credits`. A failed quota read sets `limitsError`, and a failed credit read sets `creditsError`.

</details>
