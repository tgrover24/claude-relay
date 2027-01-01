# claude-relay: proxy when reachable, your own login when not

A local relay for Claude Code and the Codex CLI in front of a
[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) server reached over Tailscale.

![How it works: Claude Code on each laptop goes through claude-relay and Tailscale to a proxy on a home server that picks a Claude account per request, and straight to Anthropic on the laptop's own login when the server is unreachable](docs/how-it-works.svg)

Setting up another machine follows [this path](docs/new-machine-setup.svg). PNG copies of both
pictures are in [docs/](docs/) for slides and messages.

For apps that start Claude Code themselves (T3 Code, IDE extensions) and for
the CLI. A small program runs on the laptop at `http://127.0.0.1:8318`, and Claude Code's
`~/.claude/settings.json` points there with **only** `ANTHROPIC_BASE_URL`. Claude Code then keeps
its claude.ai login, and for every request the relay decides:

| Situation | Where the request goes |
|---|---|
| Proxy reachable, with a Claude account signed in | Your proxy, with the proxy key in place of your login |
| Proxy unreachable (Tailscale blocked or off, proxy down, laptop at home asleep) | Straight to Anthropic, unchanged, on this laptop's own claude.ai login |
| Proxy reachable but all its accounts at their limits | The proxy's limit error is passed on (no fallback) |
| Proxy switched off on the status page | Straight to Anthropic, on this laptop's own claude.ai login |
| Anything that is not a message (account and other endpoints) | Straight to Anthropic |

Codex works the same way. `~/.codex/config.toml` sets
`openai_base_url = "http://127.0.0.1:8318/backend-api/codex"`, so Codex keeps its ChatGPT login:

| Codex situation | Where the request goes |
|---|---|
| Proxy reachable, with a Codex (ChatGPT) account signed in | Codex turns (`/responses`, also over WebSocket) go to your proxy, with the proxy key in place of your login |
| Proxy unreachable or switched off, or no Codex account on it | Straight to chatgpt.com, unchanged, on this laptop's own ChatGPT login |
| Anything else (model list, account) | Straight to chatgpt.com |

Claude and Codex are checked separately: a proxy with only Claude accounts sends Codex straight
to ChatGPT and still takes Claude, and the other way round.

The relay checks the proxy every 20 seconds, and also switches at once if a request to the
proxy fails, so a running session moves over by itself, without a restart. When the proxy comes
back, the next check moves traffic back to it.

Codex keeps one connection open for a whole session. If it was opened while the proxy was away, the
relay closes it as soon as the proxy is back and Codex is between replies, never in the middle of
one, and Codex reconnects through the proxy. Until then the status page says that a session is
still connected straight to ChatGPT.

## Install on Windows (no admin needed)

On the laptop, in PowerShell:

```powershell
$f = "$env:TEMP\install-relay.ps1"
Invoke-WebRequest https://github.com/tgrover24/claude-relay/releases/latest/download/install-relay.ps1 -OutFile $f -UseBasicParsing
powershell -ExecutionPolicy Bypass -File $f
```

It asks for the proxy address and the API key (the "API key" line of `secrets.txt` on the
machine running the proxy), unless they are already in `~/.cliproxy`. It then:

1. saves them in `~/.cliproxy`, readable only by you;
2. installs `claude-relay.exe` in `%LOCALAPPDATA%\Programs\claude-relay`;
3. sets it to start at every login, puts a **Claude relay** shortcut on the desktop and in the Start
   menu, and starts it now, with its icon by the clock;
4. sets `ANTHROPIC_BASE_URL` to `http://127.0.0.1:8318` in `~/.claude/settings.json` (a copy of
   the old file is kept as `settings.json.before-relay`) and removes any `ANTHROPIC_AUTH_TOKEN`
   or `ANTHROPIC_API_KEY` there;
5. sets `openai_base_url` to `http://127.0.0.1:8318/backend-api/codex` in `~/.codex/config.toml`
   (a copy is kept as `config.toml.before-relay`). If that file picks another `model_provider`,
   the installer warns that Codex will skip the relay.

Then restart T3 Code (or start a new thread). To update later, use the icon's menu
(below) or run the same commands again.

For the fallbacks to work, the laptop must be signed in to Claude Code with a claude.ai account
(`claude auth status` shows `"authMethod": "claude.ai"`; T3 Code signs you in the same way) and,
to use Codex, to Codex with a ChatGPT account (run `codex login` once). T3 Code lists Codex
models only when the Codex CLI is installed (`npm install -g @openai/codex`).

## Start, stop and update

The relay has an icon by the clock. Windows may put it under the **^** arrow; drag it onto the
taskbar to keep it in view. It is a green arrow while everything goes through the proxy, an orange
arrow while Claude or Codex goes direct, and a grey cross while the relay is stopped. Hover for the
state in words.

Click it to open the status page, turn **Use the proxy** on or off, stop, start or restart the
relay, or update it. While the relay is stopped, Claude Code and Codex cannot connect at all; to go
direct, untick **Use the proxy** instead. If the relay ends by itself, the icon starts it again. A
relay you stopped stays stopped until you start it or sign in to Windows again.

**Hide this icon** leaves the relay running. The **Claude relay** shortcut brings the icon back; it
also starts a stopped relay, and opens the status page when the relay already runs.

## See which account is answering

Open **http://127.0.0.1:8318/** in a browser (bookmark it, or keep it in a pinned tab). It shows:

- which account answered the last request, or that the relay is on this laptop's claude.ai login
  because the proxy is not reachable (the tab title says the same, so a pinned tab is enough);
- which account the next request goes to, and why;
- each account's 5-hour and weekly windows: how much is used and when each resets, and whether an
  account is cooling down at a limit;
- a Codex section: whether Codex goes through the proxy or uses this laptop's ChatGPT login (and
  why), which Codex account answered the last request, and each Codex account's 5-hour and weekly
  windows. The proxy learns those windows from Codex's replies, so they show "not known yet" until
  a Codex request has gone through it since it last started.

A bar turns amber from 80% used and red at 100%. The page follows the light or dark setting of the
computer; **Auto | Light | Dark** at the top right changes that for this browser. If the relay stops,
an open page says so and since when.

The page updates every 5 seconds. A Windows notification also appears when the account answering
requests changes, and when the relay falls back to the claude.ai login or goes back to the proxy.
To turn the notifications off, add `RELAY_NOTIFY=off` to `~/.cliproxy`.

The accounts need a [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) build that answers
`GET /v1/reset-aware/status` (the reset-aware routing strategy); with another proxy
the page shows only whether messages go through the proxy.

http://127.0.0.1:8318/relay/status gives the same in plain text. The log is
`%LOCALAPPDATA%\claude-relay\relay.log` (switches between proxy and direct, account changes, and
errors).

## Turn the proxy off for a while

The **Use the proxy** switch at the top of that page sends everything straight to Anthropic and
ChatGPT, on this laptop's own logins, until you turn it on again. It applies to Claude and Codex on
this laptop only, takes effect at once and needs no restart; open Codex sessions move over between
replies. The laptop must be signed in to the accounts it then uses (see the install section).

The switch is kept as `RELAY_PROXY=off` in `~/.cliproxy`, so it stays off through restarts and
updates. Do not stop the relay itself instead: Claude Code and Codex cannot connect without it.

## Uninstall

Run `uninstall-relay.ps1` from the same release. It removes the relay, its shortcuts, the login entry and the
`ANTHROPIC_BASE_URL` and `openai_base_url` settings, and keeps `~/.cliproxy`.

## Limits

- **The Claude desktop app does not use the relay**, not even its Code tab: it sets
  `ANTHROPIC_BASE_URL` itself and ignores the one in `settings.json`
  ([Claude Code docs](https://code.claude.com/docs/en/desktop)). It uses the account it is signed in
  to, with that account's limits. Use T3 Code or the CLI for the proxy's accounts.
- If the relay itself is not running, Claude Code and Codex cannot connect at all. It starts at every
  login; if it is stopped, open the **Claude relay** shortcut.
- A work laptop's security software may block programs it does not recognize. If the installer
  says the relay did not start, check with your IT rules first.
- If the network needs a corporate web proxy, set `HTTPS_PROXY` for your user: the relay uses
  it for Anthropic and ChatGPT (never for the tailnet).
- The fallback uses whichever claude.ai or ChatGPT account that laptop is signed in to, with that
  account's own limits.
- The Codex model list comes from the laptop's own ChatGPT account, so pick a model the proxy's
  Codex account can also use.
- The pictures in docs/ show Claude only; Codex takes the same path.

## Build

```sh
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=1.7.0" -o claude-relay-windows-amd64.exe .
go test ./...
```
