<p align="center"><img src="docs/assets/kalan.svg" width="68" alt=""></p>
<h1 align="center">Kalan</h1>
<p align="center">See what’s left on Codex, Claude and Antigravity.</p>

![Animated terminal preview of Kalan showing sample quota windows, reset times and credit balances](docs/assets/terminal.svg)

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/fcakyon/kalan/main/install.sh | sh
```

<details>
<summary>Windows, npm, Scoop, Go and prebuilt binaries</summary>

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/fcakyon/kalan/main/install.ps1 | iex
```

**npm (macOS, Linux, Windows)**

```sh
npm install -g https://github.com/fcakyon/kalan/releases/latest/download/kalan-npm.tgz
```

**Scoop (Windows)**

```powershell
scoop install https://github.com/fcakyon/kalan/releases/latest/download/kalan.json
```

**Go (1.26+)**

```sh
go install github.com/fcakyon/kalan/cmd/kalan@latest
```

Prebuilt archives (`darwin`, `linux`, `windows` for `arm64` and `amd64`), `checksums.txt`, `kalan.rb` and `kalan.json` are attached to [the latest release](https://github.com/fcakyon/kalan/releases/latest).

</details>

## Run

The binary runs on macOS, Linux and Windows without Node, a browser extension, a debug port or CodexBar.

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
| Google Developer | `me.developers.google.com`, `accounts.google.com`, and `google.com` cookies | `ListAccounts`, `batchexecute` (`Ro0AYc`) | Monthly cycle from grant or expiry anniversary, annual expiry |

Results are cached for 5 minutes per profile (1 minute after transient errors). Pass `--refresh` to read browsers immediately. Balances show their age, and an explicit zero means the provider reported zero. Plan renewals and grant expirations stay separate. Google annual benefits pace and report their next monthly renewal across the cycle anchored on the grant or expiry anniversary.

On macOS, reading Safari or Chromium browser profiles requires Full Disk Access for the calling terminal or host app, and decrypting Chromium cookies uses the browser's Safe Storage item in Keychain. Kalan only reads cookies and local storage from disposable copies, plus the local Antigravity `id_token_email` field in memory to match the active Google account slot, and never rotates, refreshes, logs or saves browser credentials. Access denials are not cached so another caller with permission can read right away.
