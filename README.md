<p align="center"><img src="docs/assets/kalan.svg" width="68" alt=""></p>
<h1 align="center">Kalan</h1>
<p align="center">See what’s left on Codex, Claude and Antigravity.</p>

![Animated terminal preview of Kalan showing sample quota windows, reset times and credit balances](docs/assets/terminal.svg)

## Run

From this checkout with Go 1.24 or newer, run `go install ./cmd/kalan`. The binary runs on macOS, Linux and Windows without Node or CodexBar.

```sh
kalan                 # signed-in provider CLIs
kalan --json claude   # one provider, including model-specific limits
kalan --credits       # saved balances only
kalan --demo          # try it offline
```

Kalan asks `codex`, `claude` and `agy` for usage in parallel. Each bar shows what’s left. The tick marks even spending over a quota window or dated grant. **+10pp** means you have ten percentage points more than that pace would leave.

## Add API credits

Load [extension](extension) unpacked in Chrome’s developer mode. Open a page below in English, click **Kalan → Save to Kalan**, then follow the one-time `kalan connect` prompt. Save each page again to refresh its snapshot.

| Provider | Balance | Timing |
| --- | --- | --- |
| OpenAI | [Available grants](https://platform.openai.com/settings/organization/billing/credit-grants) across grant types | [ChatGPT plan renewal](https://chatgpt.com/settings/billing) |
| Claude | [Promotional API credits](https://platform.claude.com/spending/billing) | [Next credit](https://claude.ai/settings/billing) |
| Google Developer | [Monthly benefit](https://me.developers.google.com/benefits) in the original currency | Benefit expiry only |

Balances show their age. A zero means the page reported zero. Plan renewals and grant expirations are separate. Google’s annual expiration doesn’t tell us the next monthly grant date.

<details>
<summary>Profiles, privacy and the Go API</summary>

The extension reads the selected billing page when clicked. Only the normalized amounts, currency, dates, provider and chosen profile go to the local binary. No cookies or page text are saved. Reconnect if the binary moves.

Use the same profile for both billing pages of one account. `kalan --profile work` selects those saved credits. Sign in to the matching account in each provider CLI separately.

Go callers can import `github.com/fcakyon/kalan` and call `ReadLimits(ctx, provider)` and `ReadCredits(profile, provider, time.Now())`. JSON reports include reset timestamps when supplied. A missing balance omits `credits`. A failed quota read sets `limitsError`.

</details>
