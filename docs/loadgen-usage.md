## Run the server in one terminal and loadgen in a second

Help: `go run ./cmd/loadgen -h` lists the flags.

**Terminal 1: lab-rat**
- `set -a; . ./.env; set +a`
- `go run -ldflags "-X main.version=v1" ./cmd/lab-rat`

**Terminal 2: loadgen**

| Goal | Command | Expected |
|---|---|---|
| Baseline | `go run ./cmd/loadgen -url http://localhost:8080/whoami -duration 10s` | All ok, `"v1"` at 100%, latency under a millisecond |
| No connection reuse | `go run ./cmd/loadgen -url http://localhost:8080/whoami -duration 10s -keepalive=false` | Still all ok; p50 a bit higher because every request opens a new connection |
| Timeouts | `go run ./cmd/loadgen -url 'http://localhost:8080/slow?ms=3000' -duration 5s -rps 5` | Every request counted as `timeout` (3s > 2s default) |
| Slow but ok | `go run ./cmd/loadgen -url 'http://localhost:8080/slow?ms=500' -duration 5s -rps 20` | All ok, p50 around 500ms |
| Server down | Stop terminal 1, then run the baseline | Every request counted as `conn_refused` |
| Crash under load | Run the baseline with `-duration 30s`, then `curl localhost:8080/crash` in a third terminal | Running totals go from ok to errors; the report shows mostly `conn_refused` after the crash, maybe a few `eof`/`conn_reset` |
| Startup window | Start loadgen first, then start lab-rat with `STARTUP_DELAY=5s` | About 5s of `conn_refused`, then ok |
| Early stop | Ctrl-C at any point | Report still prints |
| 4xx counted as `other` | `go run ./cmd/loadgen -url 'http://localhost:8080/slow?ms=abc' -duration 3s` | Every request counted as `other` |

Notes:
- Each 1s progress line has two parts (O1). First come the running totals. After `| win` come **that second's** counts: ok, errors, the non-zero error classes, then `| ver` with that second's versions. Results land in the window where they *complete*, so a timed-out request shows up `-timeout` after it was sent. Example: `t=  2s ok=0 errors=9 | win ok=0 errors=5 conn_refused=5 | ver`.
- The crash and startup rows preview correction C1 locally: the crash shows what a Pod with no restart looks like, and the startup row shows the window where nothing is listening.
- With one local process, the hostname counts always show 100% for one host. The skew from C2 only shows up in-cluster with 3 replicas.
- If you run it many times, build once instead of using `go run`: `go build -o bin/loadgen ./cmd/loadgen` (add `bin/` to `.gitignore`).


