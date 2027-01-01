# Coding agents in containers

ahjo can run several coding agents ("harnesses") side by side in each container. Claude Code is always enabled. The others are optional:

| ID | Agent | What containers get |
| --- | --- | --- |
| `codex` | OpenAI Codex | your ChatGPT login, without its refresh token |
| `agy` | Google Antigravity CLI | your whole Google login for Antigravity |
| `opencode` | OpenCode | the provider API keys you save in ahjo |

Start one directly with `ahjo claude <alias>`, `ahjo codex <alias>`, `ahjo agy <alias>` or `ahjo opencode <alias>`. Or let Claude call the others as ordinary commands, for example for a review:

```sh
codex exec review --base <branch>
agy -p "Review the changes against <branch>"
opencode run --standalone -m <provider>/<model> "Review the changes against <branch>"
```

Most of this page uses Codex as the example. [Antigravity](#antigravity-agy) and [OpenCode](#opencode) describe what is different for them.

## Enabling an agent

`ahjo init` asks about each one. To change your mind later:

```sh
ahjo harness list             # what is enabled, installed and logged in
ahjo harness enable codex     # install on the host, log in, pass the login to containers
ahjo harness login codex      # log in again, or with another account
ahjo harness disable codex    # stop passing the login to containers
```

`ahjo update` refreshes the enabled agents' CLIs on the host, and `ahjo doctor` checks them.

The Codex login uses a device code: Codex prints a URL and a code, and you finish in a browser on any machine. Device code login must first be enabled in ChatGPT, under Settings → Security.

For unattended setup, `ahjo init --harnesses codex` enables Codex without asking (or several: `--harnesses codex,agy,opencode`), and `--harnesses none` enables nothing new. Logging in still needs a terminal; without one, ahjo tells you to run `ahjo harness login codex` later. `-y` alone never enables Codex: on a terminal, init still asks.

The choice is stored as `harnesses = ["claude", "codex"]` in `~/.ahjo/config.toml` on the host.

**"Host" is the machine that runs Incus:** the Lima VM on macOS, the machine itself on Linux. Nothing is installed on macOS, and a Codex login on the Mac is separate and not used.

## How Codex gets into containers

If a container doesn't have Codex, ahjo installs it the next time you attach. That is a large download and uses several hundred MB, so it is worth doing once per repo rather than once per branch:

- **Repos you already have:** attach once to the repo's default branch, with `ahjo shell <repo>@<default-branch>`. Branches are cloned from that container, so those you create afterwards, or recreate with `--update`, already have Codex. Other existing branch containers install it when you attach to them.
- **Repos you add later:** run `ahjo update` once after enabling Codex. It builds Codex into the `ahjo-base` image, which only `ahjo repo add` uses. If Codex was enabled during the first `ahjo init`, the image already has it.

If you launch an agent that is missing, ahjo installs only that one and leaves other missing agents for a later attach. Otherwise it installs all missing agents, for at most 5 minutes in total. If that isn't enough, it doesn't try again in that container for 24 hours, and tells you which commands install them with more time.

If installing Codex fails, `ahjo claude` and `ahjo shell` warn and continue.

## How the login gets into containers

You log in once, on the host. Each time you run `ahjo claude`, `ahjo codex` or `ahjo shell`, ahjo copies the login to `~/.codex/auth.json` in that container, **without its refresh token**. The container can use the login but not renew it.

- **Renewal.** Codex access tokens last up to 10 days. If less than 5 days remain when you attach, ahjo renews the login on the host first. If you haven't attached to a container for longer than the token lasts, attach again to get a new one.
- **`ahjo ssh` and `ahjo ide`** don't copy the login, but they work once you have attached with one of the commands above, because the login is a file in the container.
- **Your own login in a container** is left alone. If you run `codex login` inside a container, ahjo doesn't replace that login.
- **Problems with the login** produce a warning and never stop you from attaching.

## What this exposes

- Enabling Codex passes its login to the containers of **every** repo. There is no per-repo setting.
- Any code running in a container can read the access token and use it for up to 10 days, also from outside the container. Containers never get the refresh token, so they can't extend that.
- Branch containers are cloned from the repo's default-branch container. ahjo removes its copied login from a new clone, and passes the login in when you attach.

See [CONTAINER-ISOLATION.md](CONTAINER-ISOLATION.md) for everything else that crosses the boundary.

## Removing it

`ahjo harness disable codex` stops passing the login on. Existing containers keep Codex and the login they have. On a terminal, ahjo offers to delete the copied login from running containers. It deletes only copies it made, never a login you created in the container. It can't check stopped containers, so it lists them instead.

Deleting a copy doesn't revoke the token. All copies expire within 10 days.

The host's own Codex CLI and login are left in place. Run `codex logout` on the host to remove that login.

## Antigravity (agy)

Everything above applies, except for the login itself.

**The whole login is copied.** agy can't work without its refresh token, so every container of every repo gets a login that doesn't expire. Code running in a container could copy it and keep using it, also from elsewhere, until you revoke it. That is why `ahjo init` defaults to no, even when agy is already installed.

**To revoke it,** remove Antigravity's access in your Google account, under [third-party connections](https://myaccount.google.com/connections). `ahjo harness disable agy` offers to delete the copies from running containers, but deleting a copy doesn't revoke it. Revoking also logs out the host.

**Logging in.** `ahjo harness login agy` runs `agy login --no-browser`: open the URL it prints, then paste the code back. ahjo can only copy a login that agy keeps in files. If a desktop keyring holds it instead, `ahjo harness list` says so; stop the keyring service and log in again. To switch accounts, run `agy logout` on the host first.

**First-run wizard.** The first time you start agy interactively, it asks for a theme, Google's terms and whether it may collect data. Only you can answer that, so ahjo never does it for you, and logging in doesn't complete it either. Run `agy` once on the host (on macOS, inside the VM) to go through the wizard. ahjo then tells new containers that it is completed. Until you do, each container asks. `agy -p` doesn't need it.

ahjo passes on only that the wizard is completed, not what you answered about data collection. If that matters to you, check the setting inside a container.

**Which login is whose.** In `~/.gemini/antigravity-cli/.ahjo-copied-logins`, ahjo keeps a SHA-256 hash of each refresh token it has put in a container. agy rewrites its login files when it refreshes the access token, but the refresh token stays the same, so ahjo still recognises its own copies. A login with any other refresh token is yours, and ahjo leaves it alone. ahjo then removes its own copy, so that agy doesn't mix two accounts.

ahjo also creates `settings.json` with `/repo` as a trusted workspace, if the file doesn't exist.

## OpenCode

OpenCode has no login and is not installed on the host. ahjo stores provider API keys instead:

```sh
ahjo harness enable opencode    # asks which providers to use
ahjo harness login opencode     # add or replace keys later
```

The list offers DeepSeek, Moonshot/Kimi, Kimi coding and OpenRouter. Move with the arrow keys, select with space and confirm with Enter; ahjo then asks for the keys it doesn't have yet. Press `r` on a provider to replace its saved key. Deselecting one stops passing its key on, but keeps it saved. With "Add another" you enter variable names yourself; a provider that needs several variables takes one entry for each. The keys are saved in `~/.ahjo/.env`, and their names in `~/.ahjo/config.toml`:

```toml
opencode_env = ["DEEPSEEK_API_KEY", "MOONSHOT_API_KEY"]
```

While OpenCode is enabled, ahjo sets these variables in **every** `ahjo shell`, `ahjo claude`, `ahjo codex`, `ahjo agy` and `ahjo opencode` session, so that any agent can call `opencode`. Any code in those sessions can read the keys, so set spending limits on them. `ahjo ssh` and `ahjo ide` sessions don't get them. A session that is already open doesn't see a new key.

**Visible on the host while a session runs.** ahjo passes these variables as arguments of `incus exec --env`. For as long as the session is open, other users on the host can see the values with `ps`. On macOS, the host is the VM, so only processes in the VM can. The variables in `forward_env` and a repo's GitHub token are passed the same way.

**Exported variables win.** If a variable with the same name is exported where you run ahjo, its value is used instead of the saved key. `ahjo harness login opencode` and `ahjo harness list` warn about this.

Use `--standalone`, as in the example above. Otherwise opencode may use a background server that was started without a newer key.

**Refused names.** Every process in the session sees these variables, so ahjo refuses names that would affect something other than OpenCode, both in the menu and when it forwards them:

| Names | Why |
| --- | --- |
| `ANTHROPIC_*`, `CLAUDE_*` | Claude Code prefers `ANTHROPIC_API_KEY` and `ANTHROPIC_AUTH_TOKEN` over your subscription, and would bill the API |
| `OPENAI_*`, `CODEX_*` | They can change the account or endpoint Codex uses. OpenAI doesn't document whether Codex reads `OPENAI_API_KEY`, so it is refused to be safe |
| `AGY_*`, `ANTIGRAVITY_*`, `GEMINI_*` except `GEMINI_API_KEY`, `GOOGLE_GEMINI_BASE_URL`, `GOOGLE_GENAI_USE_VERTEXAI`, `GOOGLE_GENAI_USE_ENTERPRISE` | They can change the account or endpoint Antigravity uses. It ignores `GEMINI_API_KEY` unless you select the Gemini API in its settings, and never reads `GOOGLE_API_KEY`, so both are allowed |
| `GH_*`, `GITHUB_*`, `AHJO_*`, `INCUS_*` | ahjo manages them |
| `PATH`, `HOME`, `LD_*`, `NODE_*`, proxy settings and similar | They could break the session |

To reach OpenAI models from OpenCode, use OpenRouter. If you accept the risk, `forward_env` forwards a name without this check. If a refused name is also forwarded that way, or through a repo's approved list, the warning when you attach says so.

`ahjo harness disable opencode` stops forwarding the keys and asks whether to delete them. It never deletes a key that `forward_env`, or a repo's approved list, also names.

## Troubleshooting

`ahjo harness list` and `ahjo doctor` show the state on the host.

| Problem | What to do |
| --- | --- |
| `Codex is not enabled` | `ahjo harness enable codex` |
| The device code login is refused | Enable device code login in ChatGPT under Settings → Security, then run `ahjo harness login codex` |
| Codex works on the host, but ahjo finds no login | The login is probably in the system keyring, which ahjo can't copy. `ahjo harness login codex` stores one in a file |
| Codex says it is logged out in a container | Attach again with `ahjo shell <alias>`. If ahjo warns that the login has expired, run `ahjo harness login codex` first |
| ahjo says it can't pass on your existing Codex login | It is an API-key login, for example. `ahjo harness login codex` asks before replacing it with a ChatGPT login. If you decline, containers have Codex but no login |
| A container uses the wrong account | You probably logged in inside that container. Run `codex logout` there and attach again |
| `ahjo agy` shows a first-run wizard in every container | Run `agy` once on the host and complete it there |
| Antigravity works on the host, but ahjo finds no login | The login is in the system keyring. Stop the keyring service and run `ahjo harness login agy` |
| Antigravity uses the wrong account in all containers | Run `agy logout` on the host, then `ahjo harness login agy`, and attach again |
| ahjo says it is not forwarding a name from `opencode_env` | The name is refused, see [OpenCode](#opencode). Remove it from `~/.ahjo/config.toml` |
| `OpenCode has no API key to use` | Run `ahjo harness login opencode`, then start the session again |
| Every new branch installs Codex on attach | Attach once to the repo's default branch: `ahjo shell <repo>@<default-branch>`. `ahjo update` doesn't help here, because it only affects repos you add later |
