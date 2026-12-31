# Coding agents in containers

ahjo can run several coding agents ("harnesses") side by side in each container. Claude Code is always enabled. Codex is optional.

Start one directly with `ahjo claude <alias>` or `ahjo codex <alias>`, or let Claude call Codex as an ordinary command, for example for a review:

```sh
codex exec review --base <branch>
```

## Enabling Codex

`ahjo init` asks about it. To change your mind later:

```sh
ahjo harness list             # what is enabled, installed and logged in
ahjo harness enable codex     # install on the host, log in, pass the login to containers
ahjo harness login codex      # log in again, or with another account
ahjo harness disable codex    # stop passing the login to containers
```

The Codex login uses a device code: Codex prints a URL and a code, and you finish in a browser on any machine. Device code login must first be enabled in ChatGPT, under Settings → Security.

For unattended setup, `ahjo init --harnesses codex` enables Codex without asking, and `--harnesses none` enables nothing new. Logging in still needs a terminal; without one, ahjo tells you to run `ahjo harness login codex` later. `-y` alone never enables Codex: on a terminal, init still asks.

The choice is stored as `harnesses = ["claude", "codex"]` in `~/.ahjo/config.toml` on the host.

**"Host" is the machine that runs Incus:** the Lima VM on macOS, the machine itself on Linux. Nothing is installed on macOS, and a Codex login on the Mac is separate and not used.

## How Codex gets into containers

If a container doesn't have Codex, ahjo installs it the next time you attach. That is a large download and uses several hundred MB, so it is worth doing once per repo rather than once per branch:

- **Repos you already have:** attach once to the repo's default branch, with `ahjo shell <repo>@<default-branch>`. Branches are cloned from that container, so those you create afterwards, or recreate with `--update`, already have Codex. Other existing branch containers install it when you attach to them.
- **Repos you add later:** run `ahjo update` once after enabling Codex. It builds Codex into the `ahjo-base` image, which only `ahjo repo add` uses. If Codex was enabled during the first `ahjo init`, the image already has it.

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
| Every new branch installs Codex on attach | Attach once to the repo's default branch: `ahjo shell <repo>@<default-branch>`. `ahjo update` doesn't help here, because it only affects repos you add later |
