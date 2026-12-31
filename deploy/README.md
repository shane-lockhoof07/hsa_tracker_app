# Deploying

The manifests target a single-node **k3s** cluster with its stock Traefik
ingress and `local-path` storage. Any Kubernetes with an ingress controller and
a ReadWriteOnce storage class will do with small changes.

```
deploy/
├── k8s/base/              namespace, volumes, network policies, api, worker, frontend + ingress, backup
├── k8s/demo/demo.yaml     the public demo: own namespace, no Secret, no worker, throwaway storage
├── k8s/secrets.example.yaml   the one Secret's shape (create it by hand, or keep it encrypted)
└── k8s-update.sh          apply the manifests and run a released version (nothing is built)
```

## First deploy

1. `kubectl apply -f deploy/k8s/base/namespace.yaml`, then create the Secret as
   shown in `k8s/secrets.example.yaml`.
2. Write an overlay (below), or use the base as-is on `hsa.example.com`.
3. On the node: `git checkout v1.0.0`, then
   `deploy/k8s-update.sh --version v1.0.0 --overlay ../my-config/hsa/overlay`
4. `kubectl exec -it deployment/api -n hsa-app -- /hsa-api create-admin --username alice --display-name "Alice"`
5. Set the database volume to `Retain` (the command is in `k8s/base/storage.yaml`).
6. For offsite backups, create the `rclone-config` Secret (see `k8s/base/backup.yaml`).

## Your overlay

Keep it outside this repo; it is where your hostnames and paths live.

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../../../hsa-app/deploy/k8s/base        # path to this repo's base
patches:
  - target: { kind: Ingress, name: hsa }
    patch: |-
      - op: replace
        path: /spec/rules/0/host
        value: hsa.home.example
  # Receipts on a fixed disk instead of a dynamic volume.
  - target: { kind: PersistentVolumeClaim, name: hsa-receipts }
    patch: |-
      - op: add
        path: /spec/volumeName
        value: hsa-receipts-pv
```

…plus a `PersistentVolume` named `hsa-receipts-pv` with a `hostPath` of your
choice. A `hostPath` isn't re-owned by Kubernetes: make it writable by uid
65532 (`chown -R 65532:65532 <dir>`).

**model-hub** (the home GPU queue) works with the base as-is: the namespace
label, the worker's egress rule and `OUTBOUND_ALLOW_HOSTS` are already set.
If your overlay replaces `OUTBOUND_ALLOW_HOSTS`, keep
`api.model-hub.svc.cluster.local` in it. Then add the provider in the UI
([docs/ai-routing.md](../docs/ai-routing.md#local-models-through-model-hub)).

Any **other local model** (Ollama on another machine): add its host to the
API's `OUTBOUND_ALLOW_HOSTS` and give the **worker** an egress rule to it.

`k8s-update.sh` renders with `--load-restrictor=LoadRestrictionsNone`, because
the overlay lives outside this repo.

## Update

With [app-updater](https://github.com/shane-lockhoof07/updater) in the cluster, use the button
in **Administration › Updates**. It needs Secret `hsa-updater` with `HSA_UPDATER_URL` and
`HSA_UPDATER_TOKEN`, and in your overlay a NetworkPolicy that lets the `api` pod reach it.
List the Deployments `api`, `worker` and `frontend`, and the CronJob `db-backup` both under
`cronjobs` and as `backup_cronjob`.

By hand:

```bash
kubectl -n hsa-app create job --from=cronjob/db-backup before-update   # wait for it
git fetch --tags && git checkout v1.1.0
deploy/k8s-update.sh --version v1.1.0 --overlay ../my-config/hsa/overlay
```

Without `--version` the script applies the manifests and keeps the version that runs. Set
`HSA_UPDATE_COMMAND` on the API to your own command (`{version}` is filled in) and the Updates
tab shows it when a release can't be installed with the button.

## Backups

The API writes a consistent database snapshot to `<receipts>/_db/` every night
at 02:00 (deployment time zone) and keeps 14 (plus the 5 newest made before updates); the backup CronJob syncs the whole
receipts volume to an encrypted rclone remote at 02:30. Keep the
`hsa_master_keys` value and both crypt passwords somewhere outside that remote.

Files that are gone from the volume or were replaced move to `_archive/<date>` on the remote,
where they stay for 30 days from that date.

The job fails with a message, and changes nothing on the remote, when the volume has no receipts,
or when more than 5 (or more than half) of the receipts in the backup are missing from it. That
is what an unmounted disk or a half-finished restore looks like, so look there first:
`kubectl -n hsa-app logs job/<name>`. If you removed the files on purpose, run it once like this:

```bash
kubectl -n hsa-app create job --from=cronjob/hsa-backup backup-once --dry-run=client -o yaml |
  kubectl set env --local -f - ALLOW_MISSING_RECEIPTS=true -o yaml | kubectl apply -f -
```

The Update button changes only the images. A change to the backup job itself needs
`deploy/k8s-update.sh`.
