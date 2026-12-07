# Dockerfile usage

## Build

```sh
docker build --build-arg VERSION=v1 -t lab-rat:v1 .
docker build --build-arg VERSION=v2 -t lab-rat:v2 .
```

`VERSION` is required and must match `[A-Za-z0-9._-]{1,32}`. If it's missing or invalid, the build fails (D26):

```sh
docker build -t lab-rat:x .                          # ERROR: --build-arg VERSION required, ...
docker build --build-arg 'VERSION=v1 -X x' -t x .    # same error
```

A v2 build after v1 reuses the cached `COPY` layers and Go build cache, so it only has to re-link.

## Run locally (plain Docker)

```sh
docker run --rm -p 8080:8080 -e STARTUP_DELAY=0s lab-rat:v1
curl -s localhost:8080/whoami      # {"hostname":"<container id>","pod_ip":"","version":"v1"}
```

Leave out `-e STARTUP_DELAY=0s` to see the default 10s delay before the server listens (D3, D8).

loadgen from the same image (D1):

```sh
docker run --rm --network host --entrypoint /loadgen lab-rat:v1 \
  -url http://localhost:8080/whoami -rps 20 -duration 5s
```

## Verify

```sh
# Non-root, numeric UID (D27)
docker image inspect lab-rat:v1 --format '{{.Config.User}}'         # 65532:65532

# Image ID (local content digest, C6). Record it per tag.
docker image inspect lab-rat:v1 --format '{{.Id}}'

# Layers: base layers, plus one COPY layer holding the two binaries
docker history lab-rat:v1

# Version baked in
docker run --rm -e STARTUP_DELAY=0s -p 8080:8080 -d --name lr lab-rat:v2 \
  && sleep 1 && curl -s localhost:8080/whoami; docker rm -f lr

# No shell in the final image (distroless)
docker run --rm --entrypoint sh lab-rat:v1     # fails: executable file not found
```

`Id` is the image config digest. `RepoDigests` stays empty until you push to a registry, so `Id` is the immutable identifier to record (C6).

## Size comparison (PRD §6, D29)

The builder stage is the single-stage equivalent: toolchain, source and binaries.

```sh
docker build --build-arg VERSION=v1 --target builder -t lab-rat:single-stage .
docker images --format '{{.Repository}}:{{.Tag}}\t{{.Size}}' | grep lab-rat
docker history lab-rat:single-stage
```

## Load into minikube 

```sh
minikube image load lab-rat:v1
minikube image load lab-rat:v2
minikube image ls | grep lab-rat
```

The node runtime is **containerd** (PRD K1), so `minikube docker-env` doesn't apply. To see what the kubelet actually has, run `minikube ssh -- sudo crictl images | grep lab-rat`.

## Cleanup

```sh
docker rmi lab-rat:single-stage
docker builder prune --filter type=exec.cachemount   # drop the Go build cache
```
