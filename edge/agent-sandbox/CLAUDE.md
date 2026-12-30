# agent-sandbox

A Lima VM on a Mac for running agents (tool use, code execution) against a
model server that runs natively on that Mac. The model stays on macOS because a
Linux guest on Apple Silicon has no Metal GPU; the VM is the security boundary
for everything that can act.

- `agents.yaml` -- the VM definition (Ubuntu LTS, rootless Docker, egress firewall).
- `llama-server.plist` -- LaunchAgent template for the native model server
  (llama.cpp from Homebrew) on the model port, bound to `127.0.0.1`. Like the
  VM's autostart agent it is per-user, so it runs only while that user is
  logged in. `KeepAlive` restarts it; unload with
  `launchctl bootout gui/<uid>/local.llama-server` before swapping models.
  A second model runs as a second copy of the plist with its own label,
  model paths, port and log file. The guest firewall admits only the model
  port from `agents.yaml`, so the VM cannot reach the second server. To
  reach a server from another machine, keep it bound to `127.0.0.1` and
  either use an SSH local forward or let Tailscale forward a tailnet port
  to it (`tailscale serve --bg --tcp <port> tcp://localhost:<port>`). The
  second keeps the port off the LAN and leaves who may connect to the
  tailnet policy; the server itself has no login.
- `verify.sh` -- isolation check. Run it on the Mac after any change to the
  definition and after a Lima upgrade. Pass the deployment's LAN and tailnet
  addresses as `label=host:port` arguments; they must all come back blocked.

```bash
limactl create --name=agents --tty=false agents.yaml && limactl start agents
./verify.sh "LAN router=<lan-ip>:80" "tailnet host=<name-tailscale-ip>:22"
```

## Why it is built this way

- **`host.lima.internal` (192.168.5.2) reaches the Mac's `127.0.0.1`.** On
  Lima's user-mode network a service bound to localhost on the Mac is reachable
  from the guest. Binding to localhost therefore protects nothing from the VM;
  the guest firewall is what limits it to the model port.
- **No `template:_default/mounts` base.** Lima's own `docker` template includes
  it, which mounts the home folder. A definition based on that template is not
  isolated.
- **No Docker socket forward.** The bundled template forwards the guest's
  Docker socket to the Mac. Anything on the Mac that can reach that socket
  controls the sandbox, so it is left out; use `limactl shell agents -- docker ...`.
- **Rootless Docker is what makes a guest-side firewall hold.** Changing
  nftables needs root on the VM. A container escape from rootless Docker lands
  in an unprivileged account. The Lima login user itself has passwordless sudo,
  so never run an agent directly in the VM shell: always in a container.
- **Accept before reject.** The Mac's address is inside `192.168.0.0/16`, so
  the model-port accept has to precede the private-range reject.
- **DNS is discovered at provision time** (`resolvectl dns`), not hardcoded:
  under `vz` the resolver was the gateway address, not `192.168.5.3`.

## Gotchas

- `memory` and `disk` need units (`8GiB`). A bare `60` is read as 60 bytes and
  the create fails with "disk shrinking is not supported".
- Every `script:` (provision and probe) must start with a `#!` line.
- `limactl shell` reads stdin. In a script, give it `</dev/null` or it swallows
  the rest of the script.
- `limactl snapshot` is unimplemented on the `vz` driver (Lima 2.3.1). Reset by
  deleting and recreating the VM from the definition, or `limactl clone` a
  stopped instance.
- The hostagent listens on a second localhost port besides SSH: that is its DNS
  resolver, not a forwarded guest port.
- Start at login with `limactl autostart enable agents` (`start-at-login` is
  deprecated). It writes a per-user LaunchAgent, so the VM still needs that
  user to be logged in. Bootstrapping the agent by hand does not fire
  `RunAtLoad`; test it with `launchctl kickstart gui/<uid>/io.lima-vm.autostart.agents`.
- Provision scripts rerun on every boot, so the firewall is rewritten each
  start; a manual `nft` change does not survive a restart.
