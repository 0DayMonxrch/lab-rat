## You hit the endpoints with curl while the server runs. Use two terminals.

**Terminal 1: start the server**
- `cp .env.example .env`
- `set -a; . ./.env; set +a`
- `go run -ldflags "-X main.version=v1" ./cmd/lab-rat`

Access logs print here as JSON, one line per request. If you leave `STARTUP_DELAY` unset, nothing listens for 10s.

**Terminal 2: send requests**
- `curl -i localhost:8080/whoami `          # 200 with hostname, pod_ip, version
- `curl -i localhost:8080/healthz  `        # 200, "ok"
- `curl -i 'localhost:8080/slow?ms=2000' `  # about 2s, then the whoami JSON
- `curl -i 'localhost:8080/slow?ms=abc' `   # 400
- `curl -i -X POST localhost:8080/whoami`   # 405, method routing
- `curl -i localhost:8080/crash `           # connection drops, curl exits with 52

After `/crash`, terminal 1 shows the crash requested WARN line and the process exits with code 1. Locally nothing restarts it. In the cluster, the kubelet restarts the container.