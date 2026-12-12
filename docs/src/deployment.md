# Service deployment

`menshen` can run in the background on a workstation, homelab server, or VM using macOS `launchd` or Linux `systemd`.

## 1. macOS (`launchd`)

Save the following LaunchAgent plist to `~/Library/LaunchAgents/net.liujiacai.menshen.plist`. By default, it expects the binary at `~/.local/bin/menshen` and the config at `~/.config/menshen/config.toml`:

```xml
{{#include ../configs/net.liujiacai.menshen.plist}}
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

Save the following unit file to `/etc/systemd/system/menshen.service` and replace `YOUR_USER` with your system username:

```ini
{{#include ../configs/menshen.service}}
```

Then enable and manage the service with `systemctl`:

```bash
# Customize User, ExecStart, WorkingDirectory, or EnvironmentFile if needed
sudo systemctl edit --full menshen

# Enable at boot and start immediately
sudo systemctl enable --now menshen

# Restart after editing config.toml
sudo systemctl restart menshen

# Check status and follow logs
systemctl status menshen
journalctl -u menshen -f
```

## 3. Security and storage

If `menshen` only accepts connections on your local machine, bind both listeners to loopback so other devices on your network cannot reach them:

```toml
listen = "127.0.0.1:8080"
dashboard_listen = "localhost:8081"
```

When binding to `0.0.0.0` on a LAN or cloud VM, enable `[auth]` with a strong `password` and `token`, and put TLS termination (Caddy, Nginx, or Tailscale) in front.

`storage.retention_days` (default `90`) runs a daily cleanup that deletes expired rows from `request_logs`, `response_logs`, `usage_logs`, `session_turns`, and body BLOB tables via `ON DELETE CASCADE`.
