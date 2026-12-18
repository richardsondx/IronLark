![IronLark • SSH terminal agent. Inspect a host. Review the fix. Reconnect.](docs/brand/ironlark.svg)

<p align="center">
  <a href="#copy-to-agent"><strong>Copy to agent</strong></a> ·
  <a href="#install">Install</a> ·
  <a href="#preview-gallery">Preview gallery</a> ·
  <a href="#how-to-use">How to use</a> ·
  <a href="#terminal-controls">Keys</a> ·
  <a href="https://github.com/richardsondx/IronLark/releases/latest">Latest release ↗</a>
</p>

**IronLark runs on the machine you SSH into.** Ask what broke, inspect the commands your agent proposes, and reconnect to the same running session after a dropped connection. Use `lk` for a single question or `lk agent` for an interactive terminal.

**Linux + macOS** · **AMD64 + ARM64** · **OpenAI + OpenRouter** · [AGPL-3.0](LICENSE)

## Copy to agent

Open your coding agent **on the target host**. Use the copy button on this block, paste it into the agent, and keep your API key out of chat.

```text
Install IronLark from https://github.com/richardsondx/IronLark on this host for my user.

1. Identify the OS, architecture, PATH and existing lark/lk commands.
   Support Linux or macOS on amd64 or arm64. Stop on an unsupported platform,
   an unrelated command, or an existing installation that would be overwritten.
2. Resolve the latest stable GitHub release once. Fetch and inspect install.sh
   from that exact tag. Run it with LARK_VERSION set to the tag (including v)
   and LARK_INSTALL_DIR set to "$HOME/.local/bin". Require a matching SHA-256
   in that release's checksums.txt before extraction. Stop on verification failure.
3. Use no sudo. Preserve shell startup files, configuration, policies and credentials.
   Do not read, request or display secrets. Do not start a model session.
4. From a clean temporary directory, run "$HOME/.local/bin/lk" version --verbose
   and "$HOME/.local/bin/lk" agent --help. Confirm the release version matches.
5. Report the installed path, version and verification results. Give me the PATH
   command if needed, private first-time setup options for OpenAI or OpenRouter,
   and the command to start a read-only session. Leave credential entry to me.
```

## Install

Already connected over SSH? Run these commands there. Use a fresh temporary directory to review the pinned installer.

```sh
setup=$(mktemp -d) &&
curl -fsSL https://raw.githubusercontent.com/richardsondx/IronLark/v1.1.0/install.sh -o "$setup/install.sh" &&
cat "$setup/install.sh"
```

The installer checks the archive against the release manifest, replaces `lark` in the install directory and creates the `lk` link. Check for an existing `lark` first. To use another directory, set `LARK_INSTALL_DIR`.

```sh
LARK_VERSION=v1.1.0 sh "$setup/install.sh"
export PATH="$HOME/.local/bin:$PATH"
lk version --verbose
lk agent --help
```

Choose one provider on the host. Model requests may incur charges.

| Provider | First-time setup | Start inspecting |
| --- | --- | --- |
| OpenAI | Run `lk init` privately. It writes user configuration and stores the key in `~/.config/lark/.env`. Skip it if configured. | `lk agent --read-only` |
| OpenRouter | Supply `OPENROUTER_API_KEY` through your secret manager or private environment. The built-in `balanced` profile selects `openai/gpt-4.1-mini`. | `lk agent --profile balanced --read-only` |

Type `/status` to confirm the provider, directory and read-only flag before your first request. Type `/exit` to finish. Examples below use the default provider. Add `--profile balanced` to model commands if using OpenRouter.

## Preview gallery

**Try a port change in a scratch directory.** These four views come from one real OpenSSH session on a disposable Linux host. A scripted model made the demonstration repeatable. The captures are cropped and colorized for readability. Click any frame to enlarge it.

```sh
work=$(mktemp -d) && cd "$work" &&
printf 'PORT=3000\n' > demo.conf &&
lk agent --approval confirm
```

### 01 · Check the session

Type `/status`. Look for your temporary directory and `read-only false`. This local check uses zero model requests. The demo host used the operator’s empty home directory.

[![Status shows the workspace, provider, confirm mode and zero requests](docs/brand/status.png)](docs/brand/status.png)

### 02 · Review the proposed write

```text
Change demo.conf to port 8080, then verify the saved value.
```

[![Approval for a shell redirect with medium risk, no sudo and no rollback. Allow once is selected.](docs/brand/approval.png)](docs/brand/approval.png)

The `>` in this command **replaces the entire file**. That works for this one-line fixture. For a real config with other settings, cancel with Esc and ask for a targeted edit. Choose **Allow once** only when the target and command are right. Your model may propose a different tool.

### 03 · Verify the result

[![The agent runs cat demo.conf and the terminal returns PORT=8080](docs/brand/result.png)](docs/brand/result.png)

Check the output of the second `cat`. It proves the file contains `PORT=8080`. To check a running app you would also need to inspect its listening socket or health endpoint.

### 04 · Reuse the request

[![History filtered to port shows one matching request ready to edit](docs/brand/history.png)](docs/brand/history.png)

Press **Ctrl+R**, type `port`, then press Enter to edit the request. Use Esc to leave search. To verify independently, type `/exit` and run `cat demo.conf` in your shell.

## How to use

### Find the process behind a port

```sh
lk --read-only "What is listening on TCP port 8080? Show the PID, owner and command. Tell me if permissions hide any of them."
```

Compare the process name with the service you expected before deciding whether it needs a restart.

### Diagnose a full disk without deleting anything

```sh
lk --read-only "Use df -h to find the fullest filesystem. Check only the top level of my home directory with du. Give me the three largest entries and say whether they are on that filesystem."
```

If your home directory is on another volume, inspect the affected mount separately. A large folder on the wrong volume won't explain the alert.

### Review a repository before editing

```sh
lk agent --read-only --new-thread
```

```text
Read the working tree diff and the tests closest to the changed code.
Which user-visible behavior changed? Cite file paths and give me the
smallest test command that would catch a regression. Don't run tests.
```

For a follow-up change, exit and start `lk agent --plan` in the repo. Ask for one regression test and review the proposed patch. **Plan mode can execute actions after review.**

### Triage a redacted log sample

```sh
printf '%s\n' '12:01 upstream connect refused 127.0.0.1:8080' \
  '12:02 GET /health 502' |
  lk --read-only --no-context "Explain the likely sequence using only this sample. Separate evidence from guesses and suggest one next check."
```

Use synthetic or redacted input. The configured provider can receive the prompt, file contents and command output.

### Resume after SSH disconnects

Press **Ctrl+]** to detach deliberately. After reconnecting to the same host as the same user, list workspaces and copy the key from the first column.

```sh
lk agent list
lk agent attach WORKSPACE_KEY
```

If a decision was pending, review it again. A reconnect prompt cannot answer an approval. A live runner must still exist on the host. A reboot or a host policy that kills user processes on logout can end it.

### Check background work

```sh
lk ps
lk watch list
lk recover list
```

Use `lk watch report TARGET` or `lk recover report ID` with a listed target or ID. In an interactive session, `/watch` and `/recover` start composing requests. Review the service name, allowed interventions and stop condition. Recovery can restart services.

## Terminal controls

| Key or command | What it does |
| --- | --- |
| `/status` · `/policy` | Inspect session settings and approval rules |
| Ctrl+R or Tab | Filter history, then use arrows and Enter to edit |
| Ctrl+O | Insert a newline. Bracketed paste keeps lines together until submission |
| Ctrl+A / Ctrl+E | Move to the beginning or end of a draft |
| Ctrl+W / Ctrl+U / Ctrl+K | Delete a word, the text before the cursor or the text after it |
| PgUp / PgDn | Review output and diffs while an approval is open |
| Ctrl+C | Clear the draft or interrupt a model request |
| Ctrl+] · `/exit` | Detach from a runner or end the session |

## Permissions and local data

- **Start with least privilege.** `--read-only` restricts agent actions through policy checks. It still permits model requests and local bookkeeping. Use OS isolation for untrusted code. Low-risk inspections can run immediately.
- **Review persistent access.** `lk policy list` shows saved rules. `lk policy auto-accept off` disables automatic risk thresholds. `lk policy remove ID` deletes a rule. Saved command approvals depend on the command, directory and detach setting. File approvals must cover every requested target.
- **Know what you can restore.** `lk history patches` lists saved patches. `lk undo ID` restores a file backup when available. A shell redirect, deployment or restart may have no rollback.
- **Keep credentials private.** Secret fields start masked. Ordinary chat, history and terminal recordings can retain text. Review `~/.config/lark/config.yaml`, project `.lark.yaml` and project `.env` before working in an unfamiliar checkout.
- **Control replay.** `--new-thread` starts fresh. `--no-context` skips thread replay while retaining local session data. `/clear` keeps the saved thread. Local state normally lives under `~/.local/share/lark`.

## For automation and contributors

Use `lk --json agent list` for workspace discovery and `lk --json context` to inspect context. Prefer bounded one-shot requests in automation. Interactive approvals require a human at a terminal.

```sh
go test -race -count=1 ./...
go vet ./...
make build
python3 scripts/test_agent_pty.py
python3 scripts/test_agent_ssh.py
```

Build with Go 1.24+ and Make. The PTY test drives `bin/lark` with a local model fixture. The SSH test needs Python 3.10+, Docker, an OpenSSH client and network access for Alpine packages. It creates temporary keys, disconnects during approval and checks the file before and after explicit consent.

**Upgrading** · Use `lk update` or the pinned installer above. Finish active work and restart existing runners to pick up the new build. Inline commands inherit the launch environment, so export any required PATH entries before starting.

[Releases](https://github.com/richardsondx/IronLark/releases) · [Benchmarks](BENCHMARKING.md) · [Architecture notes](docs/architecture/ironlark-improvement-implementation.md) · [Issues](https://github.com/richardsondx/IronLark/issues) · [Richardson Dackam](https://github.com/richardsondx)

Earlier translations · [Français](README.fr.md) · [Español](README.es.md) · [日本語](README.ja.md) · [中文](README.zh-CN.md)
