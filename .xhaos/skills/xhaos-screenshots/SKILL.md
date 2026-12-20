---
name: xhaos-screenshots
description: Screenshots of Xhaos's own UI for reviews and PRs. A throwaway Xhaos server plus sign-in, sample agents and theme. Builds on the workspace skill headless-screenshots.
---
# Screenshots of Xhaos

First read the workspace skill `headless-screenshots` (which browsers work in the sandbox, `setup.sh`, `shot.mjs`). This skill only adds the Xhaos parts.

1. **Start a throwaway server** from your worktree. Never the live server (port 5180) or its data:
   `bash "$SKILL_XHAOS_SCREENSHOTS/scripts/server.sh" <worktree>`
   It builds the frontend and the server, starts it on a free port with a temp database, and prints `URL=…`, `PID=…`, `LOG=…`. Stop it with `kill <PID>` when done.
2. **Shoot** with the generic script, using this skill's prepare module. It sets up the throwaway workspace (passphrase `screenshot-passphrase`), turns on developer mode and sample agents, and sets the theme on the server, since Xhaos keeps appearance there and it wins over the browser's copy:
   ```
   node "$SKILL_HEADLESS_SCREENSHOTS/scripts/shot.mjs" --url "$URL" --out "$TMPDIR/shots/out/x-dark.png" \
     --theme dark --prepare "$SKILL_XHAOS_SCREENSHOTS/scripts/prepare.mjs" --settle 4000
   ```
   - Set `XHAOS_SAMPLES=off` for no sample agents.
   - `--settle 4000` lets the "Connected to Xhaos backend" toast fade.
   - The bash call must name both skills, so both folders are readable: `"skills": ["headless-screenshots", "xhaos-screenshots"]`.
3. Shoot light and dark, desktop and `--mobile`, for every state you changed. Look at each one yourself.
