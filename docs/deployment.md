# Deployment

`menshen` can run in the background on a workstation, homelab server, or VM using macOS `launchd` or Linux `systemd`.

## 1. macOS (`launchd`)

Save the following LaunchAgent plist to `~/Library/LaunchAgents/net.liujiacai.menshen.plist`. By default, it expects the binary at `~/.local/bin/menshen` and the config at `~/.config/menshen/config.toml`:

```xml
{{#include ./configs/net.liujiacai.menshen.plist}}
```

Then load and manage the agent with `launchctl`:

```bash
# Load and start immediately (also starts automatically on login)
launchctl load ~/Library/LaunchAgents/net.liujiacai.menshen.plist

# Verify status
launchctl list | grep menshen

# Stop and unload
launchctl unload ~/Library/LaunchAgents/net.liujiacai.menshen.plist
```

> Note: macOS GUI `launchd` agents do not inherit shell variables defined in `~/.zshrc`. Put secrets directly in `~/.config/menshen/config.toml` (`chmod 600 ~/.config/menshen/config.toml`) or add `EnvironmentVariables` inside the `.plist`.

## 2. Linux (`systemd`)

Save the following unit file to `~/.config/systemd/user/menshen.service`:

```ini
{{#include ./configs/menshen.service}}
```

Then enable and manage it as a user service (no root needed). It starts automatically when you log in:

```bash
systemctl --user daemon-reload
systemctl --user enable --now menshen

# Restart after editing config.toml
systemctl --user restart menshen

# Check status and follow logs
systemctl --user status menshen
journalctl --user -u menshen -f
```

To keep it running after logout, enable lingering once with `loginctl enable-linger $USER`.

## 3. Security and storage

If `menshen` only accepts connections on your local machine, bind both listeners to loopback so other devices on your network cannot reach them:

```toml
listen = "127.0.0.1:8080"
dashboard_listen = "localhost:8081"
```

When binding to `0.0.0.0` on a LAN or cloud VM, enable `[auth]` with a strong `password` and `token`, and put TLS termination (Caddy, Nginx, or Tailscale) in front.

`storage.retention_days` (default `90`) runs a daily cleanup that deletes expired rows from `request_logs`, `response_logs`, `usage_logs`, `session_turns`, and body BLOB tables via `ON DELETE CASCADE`.
