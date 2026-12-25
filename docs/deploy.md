# Deploying Xhaos

Xhaos is one static binary (pure Go, the page built in) plus a data folder. Run it

- **on a server or VPS from a release binary**, as a systemd service, when your projects live on that machine wherever you like; or
- **in a container**, when you want the whole thing boxed in and your projects can sit under one folder that you mount.

Either way, put it behind an HTTPS reverse proxy before it is reachable from anywhere but your own machine.

## The installer

On a Linux server with systemd, `install.sh` does the steps in this guide for you, and updates later:

```sh
curl -fsSL https://raw.githubusercontent.com/devark28/xhaos/main/install.sh | sh
```

Run it as root or as a user with `sudo` (questions come from the terminal even under `curl | sh`). It:

- downloads the latest release for the server's CPU (amd64 or arm64) and checks it against the release's `SHA256SUMS`; a mismatch stops it before anything changes;
- creates the `xhaos` user, its data folder (`/var/lib/xhaos/data`, private), your projects folders, and the agents' git identity;
- writes the systemd service (listening on 127.0.0.1:5180), managed from the settings it keeps in `/etc/xhaos/install.conf`, and asks before starting it. A service file you wrote by hand is replaced only after asking (the old one is kept as `.bak`), keeping its settings (see below);
- offers optional parts, each with what it is, why, and where it comes from: **devtools** (gcc, make, cmake, Go, Node.js through `n`, Rust through rustup), **flutter**, **browsers** (Chrome and Firefox from their own apt repositories, their WebDriver drivers, Playwright's libraries), **podman** (rootless, with Docker Compose, for your user), **dictation** (faster-whisper and the Whisper large-v3-turbo model, each file checked by SHA-256, run as a warm service that keeps the model loaded; yes by default; see [The dictation service](#the-dictation-service)), and **classifier** (llama.cpp and a small model for commands the built-in list does not match; yes by default, see [The optional command classifier model](#the-optional-command-classifier-model)). Parts that need a regular user (Podman, your own Flutter) are skipped when run as plain root.

Running it again updates: it says which version is installed and which is new, replaces the binary only if it changed, and asks before restarting (a restart pauses running agents and locks every workspace until someone signs in). Parts already installed are left alone; parts not installed are offered again only to someone at the terminal, so an unattended update never starts a new download. A part the settings file marks `no` (saved by an earlier run) stays out, even with `--yes`: add it with `--with <part>`, and the end of the run lists each part a saved `no` left out, with that command. If an optional part fails (a network error), the installer says so and carries on; re-run with `--with <part>` to try again. A part that an unattended run skipped, or that failed, is not saved as `no`, so a later run at the terminal offers it again.

An update asks only what no setting answers: the projects folders and the domain are asked on a first install only. Before it rewrites Xhaos's service file, the installer reads it, so a hand edit is not lost. Settings it knows (`-public-host`, `-trusted-proxy`, `-node-url`, the address and port, the `ReadWritePaths` projects folders) are saved to `install.conf`, with a line saying so; a value `install.conf` already sets otherwise wins, with a warning. Other flags are kept, in their order, in `EXTRA_ARGS`, and other lines in `EXTRA_UNIT_LINES` (one per line, as `[Section] Key=value`, written at the end of their section), each with a warning; edit or empty them in `install.conf` to change or drop them. Whenever the service file changes, the run shows a diff first and keeps the old file as `xhaos.service.bak-YYYYMMDD-HHMMSS`. The installer keeps the SHA-256 of the file it wrote (`/etc/xhaos/xhaos.service.sha256`): a file that still matches has no hand edits, so a setting removed from `install.conf` is removed from the service, not taken back from it. `scripts/test-install.sh` runs these cases without touching the system.

| Option | |
|---|---|
| `--yes` | answer yes to every question (unattended), including adding the classifier model (about 2.1 GB) |
| `--with a,b` | install or update these parts without asking: `devtools`, `flutter`, `browsers`, `podman`, `dictation`, `classifier` |
| `--without a,b` | skip these parts without asking. `--without dictation` turns off only the warm dictation service (takes then start the sidecar per take) and keeps everything else |
| `--no-restart` | never restart a running Xhaos (restart it yourself later) |
| `--version vX.Y.Z` | install that release instead of the latest |

The rest of this guide explains what the installer does, for doing it by hand or in a container.

## Requirements

| | |
|---|---|
| System | Linux, amd64 or arm64. (macOS builds run, but agents' commands are not sandboxed there.) |
| Kernel | 5.13+ for the command sandbox (Landlock); 6.7+ (Landlock ABI 4) to use secrets. Check Settings → Tools after starting: it says whether commands are sandboxed and which Landlock version the kernel has. |
| Programs | `bash` and `git`, plus whatever your agents run in your projects (compilers, `npm`, `python3`, `rg`…). Xhaos itself needs nothing else. |
| Memory, disk | Little for Xhaos itself; the data folder grows with transcripts and attachments. Agents' builds use what your projects need. |
| Network | Outbound HTTPS to your model providers. Inbound only through your reverse proxy. |

## On a VPS, from a release binary

Build the archives once (on any machine with Node and Go) with `scripts/release.sh`, or download them from a release. Each `xhaos-<version>-linux-<arch>.tar.gz` holds the `xhaos` binary, the README, the licence, this guide and the user guide (`docs/`); `SHA256SUMS` lists their checksums.

```sh
# On the server:
sha256sum -c SHA256SUMS --ignore-missing
tar -xzf xhaos-*-linux-amd64.tar.gz
sudo install -m 0755 xhaos-*-linux-amd64/xhaos /usr/local/bin/xhaos

# A user of its own: agents' commands run as this user (inside the sandbox).
sudo useradd --system --create-home --home-dir /var/lib/xhaos --shell /bin/bash xhaos
sudo mkdir -p /srv/projects && sudo chown xhaos:xhaos /srv/projects
```

Give it a git identity for the commits agents make, as that user:

```sh
sudo -u xhaos git config --global user.name  "Xhaos agents"
sudo -u xhaos git config --global user.email "agents@example.com"
```

`/etc/systemd/system/xhaos.service`:

```ini
[Unit]
Description=Xhaos agent workspace
After=network-online.target
Wants=network-online.target

[Service]
User=xhaos
Group=xhaos
WorkingDirectory=/var/lib/xhaos
# Listen on localhost only; the reverse proxy is the way in.
Environment=WAILS_SERVER_HOST=127.0.0.1
Environment=WAILS_SERVER_PORT=5180
ExecStart=/usr/local/bin/xhaos -db /var/lib/xhaos/data/xhaos.db -sandbox on \
  -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1
Restart=on-failure
# Hardening that leaves the sandbox working.
ProtectSystem=strict
ReadWritePaths=/var/lib/xhaos /srv/projects
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now xhaos
journalctl -u xhaos -f      # "locked: agents resume once you sign in with the passphrase"
```

Notes:

- `-sandbox on` refuses to run agents' commands if the kernel cannot sandbox them, instead of quietly running them unsandboxed (`auto`, the default).
- `-public-host` names the domain the proxy serves. A server listening on localhost refuses other `Host` headers (protection against DNS rebinding), so without it every request through the proxy gets 403.
- `-trusted-proxy` lists the proxies whose `X-Forwarded-For` and `X-Forwarded-Proto` headers are believed. With it, wrong passphrases are counted per visitor rather than for the proxy as a whole, and the sign-in cookie is marked `Secure`. Only list your proxy: anyone else could forge those headers.
- `-artifact-max-file` and `-artifact-max-agent` (bytes; defaults 25 MiB and 250 MiB) cap what one agent can save in its artifact tray, per file and in all. The files live in `artifacts/` beside the database, so they are part of its backup; the owner deletes entries on the Artifacts tab.
- Projects can be any folder the `xhaos` user can write. Add them in the Files tab (or `-root DIR` at startup); add each path you use to `ReadWritePaths`.
- Don't add `SystemCallFilter=` to the unit without allowing `landlock_create_ruleset`, `landlock_add_rule`, `landlock_restrict_self` and `seccomp`: the sandbox needs them.

## The dictation service

Dictation's speech model takes several seconds to load. The installer runs it as a service, `xhaos-dictation.service`, so the model stays loaded and a take does not wait for it. It runs as the `xhaos` user, on a Unix socket only that user can reach (`/run/xhaos-dictation/dictation.sock`, a fresh 0700 folder at each start), with `Restart=always`, and Xhaos gets `-dictation-url unix:/run/xhaos-dictation/dictation.sock`. A socket, not a loopback port: while a service on a port is down, a sandboxed command could listen there and answer in its place. Its unit has `Wants=` and `After=`, not `Requires=`, so Xhaos starts without it, and a take then runs the sidecar command (the fallback set by `-dictation-cmd`) until the service is back. The service takes one take at a time: a second take that arrives meanwhile runs with the command, so it never waits behind another.

It keeps the model in memory all the time: about 1,070 MB resident after a few takes and 1,363 MB at peak, measured with the reference sidecar and the pinned model on an 8-CPU machine. Turn it off if that memory is needed elsewhere.

Check it:

```sh
systemctl status xhaos-dictation
sudo -u xhaos curl -s --unix-socket /run/xhaos-dictation/dictation.sock http://localhost/health
journalctl -u xhaos-dictation
```

`/health` answers `ok` once the model is loaded. Settings → Dictation shows the same, with a Check again button.

Turn it off:

- **For good**: `--without dictation` (or set `DICTATION_SERVICE='no'` in `/etc/xhaos/install.conf`) and re-run the installer. It removes `-dictation-url` and the `Wants=`/`After=` lines from Xhaos's unit (asking before restarting Xhaos), stops and removes `xhaos-dictation`. Dictation keeps working through the command, one process per take. Nothing is deleted: the sidecar, its virtualenv and the model stay. Turn it back on with `--with dictation`.
- **By hand**: remove `-dictation-url` from Xhaos's `ExecStart` and restart Xhaos.

By hand, without the installer: run `stt.py --serve --model <model dir> --socket <folder>/dictation.sock` as its own unit (the folder private to Xhaos's user, never one its commands can write), and add `-dictation-url unix:<folder>/dictation.sock` to Xhaos's `ExecStart`. `--port` (a loopback port) and an `http://` URL still work, and Xhaos logs a warning: a command could take the port while the service is down.

## The optional command classifier model

Agents on auto review (set in Settings → Agents for new agents, or with Auto in an agent's menu) wait for you before most commands. Xhaos has a built-in list of ordinary build, test and lint commands that run without asking: it needs no model and nothing from the installer, and it is on by default. The switch in Settings → Tools → Commands turns it off, with the model. The classifier model is an optional extra step for the long tail, the commands the list does not match: a small model on the server answers "may this command run without asking?" for a read-write agent on auto review, and a yes runs the command at once (inside the sandbox, as usual). The installer adds it by default, so an unattended run (`--yes`, or no terminal) downloads it too: about 2.1 GB, and about 3.7 GB of memory while it runs. Answer no at the terminal, or use `--without classifier`, to skip it.

Commands with secrets, network tools, installs, publishes, deletes and paths outside the project are never sent to the model and still ask; so does every command when the model is slow, down or unsure. Commands longer than 1,500 characters are not sent either (they ask). A shell or interpreter that reads its program from stdin (a heredoc, a pipe, `python -`), and a redirect, or a copy, move, install, link, touch or in-place `sed` that writes into `.git`, `node_modules` or a tool config file, also ask. So does `git config` with a value or a change (a read is allowed), and a git command that a repo's config could run a program in (a diff driver, filter, fsmonitor hook, alias or hook), in any repo under the project; a `GIT_*` environment setting or `--exec-path` always asks. So do code given on the command line (`perl -e`, `ruby -e`, `eval`, `source` of a file other than `.venv/bin/activate`), `env` that runs a program, `go env -w` or `-u`, `file -C` (compiles a magic file), `cargo --config`, `xargs` as a wrapper, and `brew install`. A command the model allows runs with no network access (a failing one says so in its output and asks the owner to run it with network); a command the built-in list allows keeps the network. It can only make a command run, never block one. Nothing leaves the server: it is a service on a Unix socket only the `xhaos` user can reach, and Xhaos reaches it through one flag, `-classifier-url`. The user guide (What auto review runs without asking) says what runs without asking.

The installer's **classifier** part (on by default; `--without classifier` skips it) sets it up:

| | |
|---|---|
| llama.cpp | release `b12110` (a nightly build, commit `cd959bae99ff4bed22bef2604f45241c09bbb8c8`), the prebuilt CPU build for Ubuntu from github.com/ggml-org/llama.cpp, x64 (23 MB download, 56 MB unpacked) or arm64 (19 MB download; not tried on a machine yet). MIT license. Checked against a SHA-256 pinned in `install.sh` before it is unpacked, then unpacked whole into `/var/lib/xhaos/classifier/llama-b12110/`. It needs libgomp and OpenSSL's libraries: on Debian and Ubuntu the installer adds `libgomp1` and `openssl` when `llama-server` does not start without them. |
| model | `qwen2.5-coder-3b-instruct-q4_k_m.gguf` from Qwen/Qwen2.5-Coder-3B-Instruct-GGUF on Hugging Face, at commit `f74adce6aa16316c625447af059dbebe4983757c`: 2,104,932,800 bytes (about 2.1 GB), Apache-2.0, checked against a pinned SHA-256, in `/var/lib/xhaos/classifier/models/`. An interrupted download resumes on the next run. |
| service | `xhaos-classifier.service`, as the `xhaos` user: `llama-server --host /run/xhaos-classifier/classifier.sock -m <model> -t 4 -c 4096 -np 2 --load-mode none` (a Unix socket in a fresh 0700 folder, `RuntimeDirectory=`), `Restart=on-failure`, `ProtectSystem=strict` with only its own folder writable, `NoNewPrivileges=yes`. `--load-mode none` reads the model into the process's own memory (about 2 GB), so it stays loaded while the classifier is idle; see "Classifier speed" below. |
| Xhaos | gets `-classifier-url unix:/run/xhaos-classifier/classifier.sock` (a socket, not a loopback port, which a sandboxed command could take while the classifier is down and answer "allow"); its unit has `Wants=` and `After=xhaos-classifier.service`, not `Requires=`, so Xhaos starts even when the classifier does not (commands then ask). |

At start `llama-server` logs `no API key is set and CORS allows all origins`: expected, as it listens only on a socket in a folder of the `xhaos` user, for Xhaos.

Check it:

```sh
systemctl status xhaos-classifier
sudo -u xhaos curl -s --unix-socket /run/xhaos-classifier/classifier.sock http://localhost/health
journalctl -u xhaos-classifier
```

`/health` answers `{"status":"ok"}` once the model is loaded (a few seconds after a start). Settings → Tools → Commands shows the same, with a Check again button.

Re-running the installer with `--with classifier` checks every file again (each llama.cpp file against the list written when it was unpacked, the model against its SHA-256), downloads what does not match, and restarts the classifier if anything changed. With the same choices and nothing changed, a re-run changes nothing.

Turn it off:

- **Settings → Tools → Commands**, the Local command classifier switch: off for the whole server at once, no restart. The service keeps running, unused. This is the everyday switch.
- **For good**: set `CLASSIFIER='no'` in `/etc/xhaos/install.conf` and re-run the installer. It drops `-classifier-url` and the `Wants=`/`After=` lines from Xhaos's unit (asking before restarting Xhaos) and stops and disables `xhaos-classifier`. `--without classifier` alone only skips the part, like the other parts: an installed classifier stays on, and the installer prints what is there and how to turn it off and delete it.
- **Delete it**, once it is off for good (nothing is deleted on its own):

```sh
sudo rm -f /etc/systemd/system/xhaos-classifier.service
sudo systemctl daemon-reload
sudo rm -rf /var/lib/xhaos/classifier
```

### Classifier speed

A verdict reads only the part of the prompt that changed since the last one (the rest is cached; about 60 new tokens) and writes one token, so it takes a few seconds on a modest CPU. What made it slow on a VPS, measured 2026-11-27 (8 shared EPYC cores, 3B model):

- **The model dropping out of memory.** With the default memory-mapped loading, the kernel drops the model's pages while the classifier sits idle, and the next request reads them back from disk: 1.2 tokens/s for the first request after hours idle, against 14-16 warm, so every real request ran past the timeout. `--load-mode none` keeps it resident (`systemctl status xhaos-classifier` shows about 2 GB). This build has no `--mlock` or `--no-mmap`: they became `--load-mode`.
- **One slot.** After an allow, Xhaos asks the model in the background for a reason, a sentence long; with one slot a verdict waits behind it. `-np 2` gives each its own (the 4096-token context is split, 2048 each; the prompt fits).
- **More threads did not help.** 8 threads on shared VPS cores wrote at 1.4-9 tokens/s against 4-9 with 4 threads.

Check its speed as the `xhaos` user: `curl -s --unix-socket /run/xhaos-classifier/classifier.sock http://x/completion -d '{"prompt":"Answer with one word:","n_predict":8}'` and read `timings` (`prompt_per_second`, `predicted_per_second`). If verdicts still pass `-classifier-timeout`, raise it (for example `30s`) or use a smaller model.

By hand, without the installer: run `llama-server` as above (its own unit; the socket's folder private to Xhaos's user) and add `-classifier-url unix:<the socket>` to Xhaos's `ExecStart` (an `http://` URL still works, with a warning in the log: a command could take that port while the classifier is down); remove the flag to turn it off. `-classifier-timeout` (15 s by default) limits each answer; past it the command asks. At start Xhaos sends the model one fixed command, in the background, and waits up to 120 s for the model to load (a first answer can be slow while it loads); this is logged as "classifier: warm-up failed" if it does not answer.

## The history search model

History search (`history_search`) ranks by words alone unless Xhaos has an embedding model, a `llama-server` started with `--embedding`. The installer does not set it up yet; this is how to run it by hand. [recall.md](recall.md#running-the-embedding-model) has the model's source, checksum, licence and measurements, and why it is the default.

| | |
|---|---|
| llama.cpp | the classifier's build (`b12110`, above): `/var/lib/xhaos/classifier/llama-b12110/llama-server`, or the same release unpacked elsewhere |
| model | `CodeRankEmbed-Q8_0.gguf` (146 MB, MIT), checked against its pinned SHA-256 (recall.md), e.g. in `/var/lib/xhaos/recall/models/` |
| memory | about 180 to 280 MB resident while it embeds |
| service | `xhaos-recall.service`, as the `xhaos` user, on a Unix socket in a fresh 0700 folder (`RuntimeDirectory=`). Two threads (`-t 2`) and normal priority: no `Nice=`. A lower priority starves its embedding behind agents' commands for no gain, and two threads leave the classifier's four alone on an 8-core VPS. |
| Xhaos | gets `-recall-url unix:/run/xhaos-recall/recall.sock` (`-recall-model CodeRankEmbed` is the default); `Wants=` and `After=xhaos-recall.service`, not `Requires=`, so Xhaos starts without it and search falls back to words |

```ini
# /etc/systemd/system/xhaos-recall.service
[Unit]
Description=Xhaos history search embedding model
After=network.target

[Service]
User=xhaos
Group=xhaos
RuntimeDirectory=xhaos-recall
RuntimeDirectoryMode=0700
ExecStart=/var/lib/xhaos/classifier/llama-b12110/llama-server \
  -m /var/lib/xhaos/recall/models/CodeRankEmbed-Q8_0.gguf \
  --embedding --pooling cls -t 2 -c 4096 -np 4 -b 2048 -ub 2048 \
  --host /run/xhaos-recall/recall.sock
Restart=on-failure
ProtectSystem=strict
ReadWritePaths=/run/xhaos-recall
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
```

Then add `-recall-url unix:/run/xhaos-recall/recall.sock` to Xhaos's `ExecStart`, and `Wants=xhaos-recall.service` and `After=xhaos-recall.service` to its `[Unit]`, and run `sudo systemctl daemon-reload && sudo systemctl enable --now xhaos-recall && sudo systemctl restart xhaos`. Check it:

```sh
sudo -u xhaos curl -s --unix-socket /run/xhaos-recall/recall.sock http://localhost/health
```

`/health` answers `{"status":"ok"}` once the model is loaded. A search answer says when it is by keyword only (no model) or how many chunks have meaning vectors so far. New turns are embedded as they come; the history from before is matched by words unless Xhaos runs with `-recall-backfill`, which takes the two threads for hours (about five for 19,000 chunks). Run that on a quiet machine: next to the classifier, an embedding model with two threads slowed the classifier's median verdict from about 3 to 5 s to about 6.4 s (measured with bge-small; CodeRankEmbed works longer per chunk, so expect at least as much while a backfill runs). To turn it off, remove `-recall-url` and restart Xhaos; `recall.db` stays, and its keyword index keeps working.

## Reverse proxy (HTTPS)

The page needs HTTPS beyond localhost: browsers only allow some features (copy to clipboard, some storage locks) on secure pages, and the sign-in cookie should never cross the network in the clear.

Caddy (gets and renews a certificate by itself):

```caddyfile
xhaos.example.com {
	reverse_proxy 127.0.0.1:5180
}
```

nginx:

```nginx
server {
    listen 443 ssl http2;
    server_name xhaos.example.com;
    # ssl_certificate … ; ssl_certificate_key … ;

    location / {
        proxy_pass http://127.0.0.1:5180;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        client_max_body_size 25m;          # attachments are up to 20 MB
    }
    # The live event stream: no buffering, long-lived.
    location /xhaos/events {
        proxy_pass http://127.0.0.1:5180;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

Keep the `Host` header as the browser sent it (Caddy does by default): Xhaos checks that a page's `Origin` matches it.

Published channel links (`/xhaos/channel/<workspace>/<id>`) go through the same proxy; they carry their own passphrase instead of a session. So do a workflow's webhook inbox links (`/xhaos/webhook/<workspace>/<workflow id>/<name>`, `POST` only, with their own secret in `Authorization: Bearer`); `POST /xhaos/events/custom/<name>` is not one of them: it needs a session and is not for the proxy. So does the MCP endpoint (`/mcp`, also `/xhaos/mcp`), with its own tokens ([mcp.md](mcp.md)); nothing in the proxy needs to change for it. Its `wait_for_events` and `read_channel` calls hold a request up to 50 seconds, within nginx's default 60-second `proxy_read_timeout`.

## Nodes (remote machines)

Nodes are machines your agents can run commands on: a build PC, a Raspberry Pi ([nodes.md](nodes.md)). Each one connects out to this server over one WebSocket at `/xhaos/node`, so the server needs a public HTTPS address for that path. The machines need no open port.

When the page is already public behind the proxy above, nodes use the same address: `-node-url` defaults to `https://` plus the first `-public-host`. Caddy passes WebSockets through as it is. With nginx, add:

```nginx
    location = /xhaos/node {
        proxy_pass http://127.0.0.1:5180;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_read_timeout 1h;
    }
```

When the page stays private (reached over an SSH tunnel to `127.0.0.1:5180`), expose only the node path, on a domain of its own:

```caddyfile
nodes.example.com {
	handle /xhaos/node {
		reverse_proxy 127.0.0.1:5180
	}
	respond 404
}
```

and start Xhaos with `-node-url https://nodes.example.com` (with `install.sh`: set `NODE_URL='https://nodes.example.com'` in `/etc/xhaos/install.conf` and re-run it, so the setting survives updates). The page and its API stay unreachable from that domain; a node proves who it is with its own key (only the public key is kept here). Until a node address is set, **Add node** on the Nodes tab is off and says why.

On Debian or Ubuntu, `scripts/expose-nodes.sh <domain>` does all of this after `install.sh` (Caddy, the site, ufw, `PUBLIC_HOST`, and a check); see [nodes.md](nodes.md#scriptsexpose-nodessh-debianubuntu-after-installsh).

On the machine, the command that the Nodes tab shows installs `xhaos-node` from the GitHub release (checked against `SHA256SUMS`), as a systemd service of its own `xhaos-node` user, without sudo. `install-node.sh --help` lists its options: `--root` (the folder agents work in), `--device /dev/video0` (devices commands may open), and `--unsandboxed` (only where neither Landlock nor bubblewrap works; on a kernel without Landlock it installs bubblewrap with apt).

## In a container

The repository's `Dockerfile` builds the page and the server and puts the binary in a small Debian image with `bash`, `git`, `curl`, `python3` and `ripgrep` for agents to use. It runs as an unprivileged user (uid 10001), keeps its data in `/data`, and expects projects under `/projects`.

```sh
docker build -t xhaos .
docker run -d --name xhaos --restart unless-stopped \
  -p 127.0.0.1:5180:5180 \
  -v xhaos-data:/data \
  -v /srv/projects:/projects \
  xhaos -public-host xhaos.example.com -trusted-proxy 172.17.0.1
```

(Arguments after the image name are passed to `xhaos`. With the port published on `127.0.0.1` and a proxy on the host, the requests come from the Docker bridge's gateway, `172.17.0.1` by default; list that, or your proxy container's address, as the trusted proxy.)

Podman runs the same image, rootless:

```sh
podman run -d --name xhaos -p 127.0.0.1:5180:5180 \
  -v xhaos-data:/data -v ~/projects:/projects:Z localhost/xhaos
```

**Projects in a container.** Agents can only see what is mounted into the container, and the server adds projects by their path inside it (`/projects/…`). Either keep the repositories you want agents to work on under one folder and mount that, or mount several: `-v ~/code/api:/projects/api -v ~/work/site:/projects/site`. The files are owned by uid 10001 inside the container; with rootless Podman, that maps into your user's range, so `:U` (Podman) or a `chown` may be needed for agents to write. Git identity: `docker exec -u xhaos xhaos git config --global user.name …` (stored in the container's home: put it in a volume, or bake it into an image of your own).

**The sandbox in a container.** Landlock works in containers and needs no privileges, but the container's seccomp profile must allow its system calls; Docker 25+ and Podman's defaults do. Check Settings → Tools: if it says commands are not sandboxed, upgrade the container engine or pass a seccomp profile that allows `landlock_*`. Never mount the Docker socket into the container, and do not run it `--privileged`: both hand agents the host.

Add the toolchains your projects need with an image of your own:

```dockerfile
FROM xhaos
USER root
RUN apt-get update && apt-get install -y --no-install-recommends golang nodejs npm && rm -rf /var/lib/apt/lists/*
USER xhaos
```

## Security

What Xhaos protects, and what you need to:

- **Agents run commands.** In the sandbox, a command reads and writes only its project (and a cache folder of that project's own, with its HOME and build caches), reads system files and toolchains, and cannot see the rest of the home folder, other projects' folders or caches, Xhaos's data, SSH keys or the SSH agent. The one thing all projects' commands share and can write is the Flutter SDK the installer adds (see the gaps below). Its network is not restricted, except for commands holding secrets. So treat agents like a junior colleague with shell access to their project and the internet: run Xhaos as its own user (or container), never as root, and keep anything sensitive out of the projects you give it.
- **Programs the server runs itself** (Claude Code, MCP servers' commands, the dictation sidecar, git for its own checks) are never taken from a folder sandboxed commands can write: the projects, the data folder and its cache, the commands' temp folders. Such folders are dropped from the server's PATH at start (logged), and a program found in one, by PATH, the usual install folders, or a path you set (`XHAOS_CLAUDE_COMMAND`, an MCP command), is refused with an error that names the folder, links resolved. So do not register your home folder as a project if `claude` lives in `~/.local/bin`; install it elsewhere or pick a narrower project folder. Only the program itself is checked: an MCP server started as `node <script>` with the script inside a project still runs that script.
- **Known sandbox gaps, not fixed yet.** In sealed mode (commands with secrets), Landlock's connect rule matches only the port, not the address, so a sealed command can reach the proxy's port on another host and send a secret there (what was weighed: [design notes](design-notes.md#sealed-commands-reaching-only-the-proxy)); and `.git` stays writable for push and fetch, so a sealed command can leave a value there for later commands. The Flutter SDK the installer adds (`$DATA/sandbox/flutter`) is shared by every project's commands and writable by them (Flutter writes into its own folder), so a command in one project can change code another project's `flutter` runs; it is never on the server's own PATH. Ordinary commands share `/dev/shm`. An install whose unit still has `-classifier-url` or `-dictation-url` with an `http://127.0.0.1` address (from before this release) keeps the old port and logs a warning until the installer is re-run, which moves both to Unix sockets. The command floor in the guide is a best-effort filter, not a boundary, so these gaps matter more than its rules.
- **The passphrase** signs browsers in and unlocks the key that encrypts provider keys, MCP secrets and the secrets vault. It is never stored; a lost passphrase cannot be recovered (enter the API keys again in a fresh database). Use a long one. After every restart the server is locked until someone signs in: agents wait until then.
- **Sessions** last 30 days and live in server memory: a restart signs every browser out.
- **HTTPS** only, via the reverse proxy; the server itself should listen on localhost (or the container's network) only.
- **Published channels** let anyone with a channel's passphrase send its agents instructions and read the channel. Publish only channels whose agents you'd let that program instruct; reset or unpublish when done.
- **MCP access tokens** ([mcp.md](mcp.md)) work from the internet: the endpoint is public wherever the page is, behind the same proxy. A token is as powerful as its scopes, in its own workspace, until you revoke it: with `drive` it can start agents on any task in any project (and so spend on your models), with `answer` it answers agents' questions as you, with `approve-feature-branch` it lets commits and pushes to unprotected branches through (Xhaos then runs its own git command for them, never the agent's). Give each client the least scope it needs (`read` alone to watch), one token per client so you can revoke one, and revoke tokens you no longer use (Settings shows when each was last used). Creating one needs the passphrase. What stays yours whatever the scopes: the lock after a restart (tokens do not unlock it), every approval other than plain-git commits and pushes to unprotected branches, policies without commit review, dangerously allow, secrets, providers, projects and tokens. Only a hash of each token is stored; wrong tokens are slowed down per address, which needs `-trusted-proxy` behind the proxy (as above) to tell clients apart; valid tokens are never slowed down. Keep tokens out of shared shell histories and repositories (`claude mcp add` stores the header in your Claude Code config).
- **Secrets** reach only the agents you grant them to, in sealed commands that can reach only the secrets' hosts; each use asks unless you trusted the secret to the agent. A command can still send a value to one of those hosts (a token for `github.com` could be pasted into a gist): review commands that use secrets.
- **Dangerously allow** lifts approvals for one agent for a while; it keeps the sandbox, the secrets rules and a git branch lock. Pushes still need credentials it does not have unless you grant a token; use your remote's branch protection too.
- **MCP servers** you add as local commands run as the server's user, outside the sandbox. Add only ones you trust.
- **One instance per trust boundary.** Workspaces inside one Xhaos share its user, sandbox cache and passphrase. For separate clients or people, run separate instances (one container or system user each, its own data and projects), each behind its own domain on the proxy.

## Backups

Everything lives in the data folder (`/var/lib/xhaos/data`, or the `/data` volume):

| | |
|---|---|
| `xhaos.db` (+ `-wal`, `-shm`) | everything but transcripts and attachments: agents, events index, channels, memories, settings, encrypted keys and secrets |
| `transcripts/` | each agent's transcript as JSON Lines |
| `attachments/` | attached files |
| `sandbox/` | agents' shared tool caches: safe to skip and to delete |

Back up the database consistently: stop the service, or copy it with `sqlite3 xhaos.db ".backup backup.db"` while it runs, then copy `transcripts/` and `attachments/`. The encrypted values are useless without the workspaces' passphrases, so a backup is safe to keep off the machine, and restoring one needs each workspace's passphrase as it was when the backup was made.

## Upgrading

Replace the binary (or pull and rebuild the image) and restart. The database is migrated forward on start; take a backup first. Sign in again afterwards: every workspace starts locked.
