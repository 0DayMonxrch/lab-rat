# Kubernetes deploy guide (minikube)

How to deploy, verify, reach, update and tear down lab-rat on local minikube.

## Environment

| Item | Value |
|---|---|
| Cluster | minikube v1.37.0+, 1 node, docker driver, **containerd** runtime |
| Docker | Docker Desktop with the containerd image store |
| kube-proxy | `iptables` mode |
| Namespace | `lab-rat`  |
| In-cluster DNS | `lab-rat.lab-rat.svc.cluster.local` |

## Layout

```
deploy/
├── 00-namespace.yaml          # Namespace lab-rat. The 00- prefix makes it apply first.
├── deployment.yaml            # Deployment lab-rat: 3 replicas, lab-rat:v1
├── service-clusterip.yaml     # Service lab-rat: ClusterIP, 80 → http (8080)
├── service-nodeport.yaml      # Service lab-rat-nodeport: NodePort 30080 → http
└── experiments/               # NOT in the baseline apply
    └── loadgen-pod.yaml       # bare Pod lab-rat-loadgen, run on demand
```

`kubectl apply -f deploy/` is not recursive, so `experiments/` is never applied by accident.

## 1. Prerequisites

```sh
minikube status
kubectl config current-context                     # minikube
minikube ssh -- sudo crictl images | grep lab-rat  # v1 and v2 present
```

If the images are missing or were rebuilt, build them (`docs/Dockerfile-usage.md`), then load them:

```sh
minikube image load lab-rat:v1
minikube image load lab-rat:v2
```

Check that the node's config digests match the README. To find an image's config digest on the Docker side, run `docker save lab-rat:v1 | tar -xO manifest.json` and read the `Config` field (K7).

Optional: `kubectl config set-context --current --namespace=lab-rat`. The manifests don't rely on it, because each one sets `metadata.namespace`. The commands below pass `-n lab-rat` explicitly anyway.

## 2. Deploy from scratch

```sh
cd /home/zdmonarch/projects/lab-rat
kubectl get ns lab-rat                       # must be NotFound (not Terminating)
kubectl apply -f deploy/00-namespace.yaml
kubectl apply --dry-run=server -f deploy/    # server-side schema validation
kubectl diff -f deploy/                      # what will change
kubectl apply -f deploy/
```

Run the server-side dry run only once the namespace exists. Until then, every namespaced object fails with `namespaces "lab-rat" not found`, and none of their fields get validated.

Watch the Pods come up in a second terminal. Start this before you apply:

```sh
kubectl -n lab-rat get pods -w -o wide
```

**Expected:** Pods show `1/1 Ready` within seconds, but the app only listens about 10s later (`STARTUP_DELAY`). There's no readiness probe yet, so Ready only means "the container started".

## 3. Verify

```sh
kubectl -n lab-rat get deploy,rs,pods,svc -o wide --show-labels
kubectl -n lab-rat get endpointslices -l kubernetes.io/service-name=lab-rat -o wide
kubectl -n lab-rat describe deploy lab-rat
kubectl -n lab-rat logs <pod>                 # JSON: "listening", then one line per request
kubectl -n lab-rat get pod <pod> -o jsonpath='{.metadata.ownerReferences}'
kubectl -n lab-rat get pod <pod> -o jsonpath='{.status.qosClass}'   # BestEffort (D37)
```

**Healthy state:**
- Deployment `3/3`.
- One ReplicaSet, `lab-rat-<pod-template-hash>`.
- 3 Pod IPs in the EndpointSlice.
- Both Services selecting `app=lab-rat`.

## 4. In-cluster testing (loadgen Pod, D38)

The image is distroless and has no shell or curl. Use the loadgen Pod instead:

```sh
kubectl -n lab-rat delete pod lab-rat-loadgen --ignore-not-found   # a bare Pod never re-runs (D2)
kubectl apply -f deploy/experiments/loadgen-pod.yaml
kubectl -n lab-rat logs -f lab-rat-loadgen
```

To test a different endpoint, edit `args` in a copy of the file or in place. For example:
- `-url=http://lab-rat.lab-rat.svc.cluster.local/slow?ms=500`
- `/healthz`

Each progress line shows running totals, then that second's window (O1):

```
t=  3s ok=60 errors=0 | win ok=20 errors=0 | ver "v1"=20
```

Requests are counted in the second they *complete*. A timeout shows up `-timeout` after the request that caused it.

**Don't** use `kubectl port-forward svc/lab-rat` to test balancing. It picks one Pod and tunnels straight to it, bypassing kube-proxy.

To target a single Pod on purpose, for example for `/crash` in E2:

```sh
kubectl -n lab-rat port-forward pod/<pod> 8080:8080
curl -i localhost:8080/crash
```

## 5. Access from the host (WSL)

`curl $(minikube ip):30080` **hangs** on this setup (K8/C7):
- The node sits on Docker Desktop's VM network.
- WSL routes that address through its default gateway, which drops the packets silently. A dropped connection hangs; a rejected one would fail immediately.

Use the minikube tunnel. Keep its terminal open:

```sh
minikube service lab-rat-nodeport -n lab-rat --url     # prints http://127.0.0.1:<port>
curl -s http://127.0.0.1:<port>/whoami
go run ./cmd/loadgen -url http://127.0.0.1:<port>/whoami -duration 10s
```

The tunnel enters the node and then goes through the NodePort and kube-proxy. It adds a hop that a real cluster doesn't have, so don't compare its latency with in-cluster runs.

To prove the NodePort itself works, bypassing the host network:

```sh
minikube ssh -- curl -s localhost:30080/whoami
minikube ssh -- sudo iptables-save | grep lab-rat     # KUBE-SVC → KUBE-SEP → Pod IPs
```

## 6. Update (rolling update): declarative only

`kubectl set image` is not used (PRD E3). Instead:

1. Edit `deploy/deployment.yaml`:
   - set `image: lab-rat:v2`;
   - update the `kubernetes.io/change-cause` annotation. If you forget, `rollout history` shows the old text against the new revision.
2. Run:
   ```sh
   kubectl diff -f deploy/deployment.yaml
   kubectl apply -f deploy/deployment.yaml
   kubectl -n lab-rat rollout status deploy/lab-rat
   kubectl -n lab-rat get rs -w
   ```
3. Read the history:
   ```sh
   kubectl -n lab-rat rollout history deploy/lab-rat
   kubectl -n lab-rat rollout history deploy/lab-rat --revision=<N>
   ```

**Strategy (D34):** `maxSurge: 1`, `maxUnavailable: 0`, `minReadySeconds: 0`. The rollout adds one new Pod, then removes one old Pod, three times.

**What does *not* trigger a rollout:**
- Rebuilding or reloading an image under the same tag (C3b).
- Changing anything outside `spec.template`.

`kubectl rollout restart` does trigger one, but it creates a new revision. Avoid it before E5, or the revision history will no longer match the experiment.

## 7. Teardown and rebuild

```sh
kubectl delete -f deploy/        # or: kubectl delete ns lab-rat (also removes experiment Pods)
kubectl get ns lab-rat           # wait until NotFound
kubectl apply -f deploy/
```

Namespace deletion is asynchronous. Applying again while it's still `Terminating` fails with `object is being deleted`.

Use teardown and rebuild, not `rollout restart`, whenever you need a clean revision 1. One example is after reloading images ahead of E3 or E5.

## 8. Known gaps (accepted, D37)

There's no securityContext, no resource limits, no probes, and the ServiceAccount token is mounted in every Pod. `/crash` and `/slow` can be reached by anything in the cluster, because there's no NetworkPolicy. All of this is deferred on purpose to the hardening phase. Never expose the tunnel beyond localhost.
