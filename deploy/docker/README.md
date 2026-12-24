# Container image

For NAS systems with Docker (Synology Container Manager, QNAP Container
Station, Unraid, TrueNAS, UGREEN, fnOS, OpenMediaVault, CasaOS) and any Linux
Docker host. Architectures: amd64, arm64, armv7, armv6, 386, riscv64.

```sh
docker compose up -d
docker exec openplayx-connector openplayx-connector renew-bootstrap --print
```

Open `http://<host LAN IP>:9080`, sign in with the printed credential (valid
for 15 minutes) and set a password of at least 16 characters. Then create a
pairing code and scan it in the App.

`./data` holds the Space binding and credentials. Keep it private and back it
up; removing the container does not touch it.

| Variable | Meaning |
|---|---|
| `PUID`, `PGID` | Account that owns `/data` and runs the program (default 10001). Root is refused. |
| `OPENPLAYX_CONNECTOR_PORT` | Manager port, when 9080 is taken |
| `OPENPLAYX_CONNECTOR_ALLOWED_HOSTS` | Extra addresses you open the manager with, comma separated (bridge networking, host names) |
| `OPENPLAYX_CONNECTOR_ADMIN_PASSWORD_FILE` | File with the first administrator password; `OPENPLAYX_CONNECTOR_ADMIN_PASSWORD` takes the value itself. Only used while no password is set. |
| `OPENPLAYX_CONNECTOR_PRINT_BOOTSTRAP=1` | Print the first sign-in credential to the container log |

## Without host networking

Docker Desktop (Windows, macOS) runs containers in a virtual machine; the
desktop installers are the better choice there. If you need bridge networking,
publish the same port and name the address you open:

```sh
docker run -d --name openplayx-connector --restart unless-stopped \
  -p 192.168.1.10:9080:9080 -e OPENPLAYX_CONNECTOR_ALLOWED_HOSTS=192.168.1.10 \
  -v openplayx-connector:/data ghcr.io/openplayx/openplayx-connector:latest
```

LAN scanning then only sees the container network; add services by address,
and use the host's LAN IP instead of `127.0.0.1`.

Never forward the manager port on your router.

## Build

`scripts/build-image.sh` builds for this machine; `scripts/build-image.sh --push`
publishes all architectures.
