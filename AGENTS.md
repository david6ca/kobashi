# Kobashi

Local bridge that proxies inference for Codex, Claude Code, WorkBuddy, and Google Antigravity.

- Display name and artifacts: `Kobashi`, `Kobashi.app`, `Kobashi.exe`
- macOS bundle ID: `com.pomegram.kobashi`
- Preserve existing state identifiers: `~/.kobashi`, startup registration keys, ports, and the `kobashi` client provider ID (accepting legacy `ModelBridge` when updating an existing registration). Do not duplicate saved logins or providers.

## NEVER kill the running Kobashi process

**Kobashi is the user's live connection to the AI they are talking to right now — including this session.** Killing it cuts the conversation mid-flight.

Never run any of these in any form:

- `pkill -f kobashi` / `pkill -f Kobashi.app` / `pkill -f kobashi-arm64`
- `killall Kobashi`
- `kill <pid>` against a Kobashi process
- `launchctl kickstart -k` on anything Kobashi-related

The same applies to Claude Desktop (`/Applications/Claude.app`) when it is the active surface.

If a task requires a restart, complete everything else (including copying the build to `/Applications/Kobashi.app`), then stop and ask the user to quit and relaunch Kobashi themselves.

## Ports

- `18921` — Codex bridge (`~/.codex/config.toml` → `model_providers.kobashi`)
- `18923` — Claude gateway (`~/.claude/settings.json`, Claude Desktop managed-config)
- `18926` — WorkBuddy Chat Completions endpoint (independent toggle; explicit model IDs `kobashi/<wire-id>`, no virtual Kobashi/Auto model)
- `18927` — Google Antigravity OAuth-preserving BYOM + CloudCode/AICode passthrough & Gemini wire endpoint (`CLOUD_CODE_URL`, `GOOGLE_GEMINI_BASE_URL`, `AICODE_ENDPOINT_URL`, `GEMINI_API_KEY`, CLI `~/.gemini/antigravity-cli/settings.json`, IDE `settings.json`, plus legacy OpenAI-compatible fallback)

A port showing as busy is normal operation, not a stale process to clean up.

## Config injection & session state

- **Session state:** `~/.kobashi/session.json` (`chmod 600`, holds `github_token`). `App.initialize()` migrates legacy `~/.codex/ccb-session.json`; never write Kobashi state under `~/.codex/`.
- **Codex & Claude:** `App.injectCodex()` / `App.injectClaude()` inject at startup; `App.restoreCodex()` / `App.restoreClaude()` undo on exit.
  - Codex uses `experimental_bearer_token = "PROXY_MANAGED"` with `requires_openai_auth = true` so the ChatGPT account stays visible. Never replace a normal `auth.json` or inject global OpenAI API credentials; only recover an exact Kobashi-managed placeholder from backup.
  - Keep `restoreConfig()` surgical: remove only the injected `model_provider` line and `[model_providers.*]` section, never delete `config.toml`.

## UI & appearance

- **Feedback:** Successful operations are silent. Bridge toggles show `Working...` in the row's status slot, then `Active` or `Paused` without shifting layout. Startup shows `Starting...` until `/api/status` reports `ready`. Keep polling errors separate from action errors (clear recovered transport errors, keep actionable errors visible). Main-screen errors temporarily replace usage details without moving account info or toggles.
- **Theme:** Appearance (`Auto`, `Light`, `Dark`) lives in Settings, never in the main header. Brand accents use Pomegram berry pink (`#E94F76`) and coral orange (`#FF9166`) with warm tinted neutrals; status indicators remain semantic (green active, red error, neutral gray paused). Respect Reduce Transparency, Increase Contrast, and original brand artwork.
- **Client rows:** Ordered `Codex`, `Claude Code`, `WorkBuddy`, and `Google Antigravity` (without `Bridge`). Mouse selection has no thick row border; keyboard focus remains visible.
- **macOS layout:** Solid black upper account/titlebar area (ending at y=91, no border, no app title/logo/version) and one edge-to-edge native glass lower region (`NSVisualEffectView` `.sidebar`, `.behindWindow`, transparent window background; do not stack `NSGlassEffectView` or force `darkAqua`). Settings is a borderless 32pt gear in the unified toolbar; Back uses a 16pt regular SF Symbol chevron (Escape returns to main; no Done button, no Quit link in Settings). Privacy Statement lives only in the macOS app menu. Native chrome does not mirror in RTL.
  - Sizes: connected main `400×303`, Settings `400×220`, local model setup `400×212`, GitHub device setup `400×232`. Changing views preserves the window's top edge.
  - Margins & typography: 28pt side margins on main (24pt side/bottom in Settings and Add account, navigation glyphs at x=24, 13pt regular nav titles at y=8, 12pt body/client labels). Account label + chevron form one menu button; `NSPopover` provides native material.
  - App and menu-bar marks: two outlined circles joined by a thin line; menu-bar mark is a monochrome template with 1.5pt strokes.
- **Windows layout:** Retains native titlebar and Win32 controls (`400×312` connected main, `400×236` Settings, 28pt account card insets, Settings heading at y=24).
- **Account flows:** Account menu offers `Add GitHub account` (no local model entry). When no account is set up, Kobashi goes straight to the GitHub device-code login page (title at x=24, no Back chevron, Settings gear visible). GitHub setup uses device authorization only (no manual token input, no auto-launched browser, ignore late responses after cancel, back chevron in secondary states). Adding an account from a connected state preserves the active account until setup succeeds, and Back returns to the saved source.

## Build

```bash
go run ./cmd/build -target darwin   # Go + Cocoa → dist/Kobashi.app
go run ./cmd/build -target windows  # Go + Win32 → dist/Kobashi.exe
```

- Version comes from `package.json` only (embedded via linker flags and platform metadata without modifying source files).
- Requires Go 1.27+ (and Xcode Command Line Tools on macOS); macOS targets 13+. Released apps require no third-party runtime.
- `cmd/build` stages sources, caches, and intermediates in a local temporary directory outside OneDrive and the checkout (`KOBASHI_BUILD_TMPDIR` overrides). Do not bypass the staging wrapper.
- Only `Kobashi.app` / `Kobashi.exe` and `SHA256SUMS.txt` go into `dist/`.
- Copy the finished app to `/Applications/Kobashi.app` before launching (`open -a Kobashi` matches by bundle ID and can otherwise launch a build copy).
