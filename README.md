# NamespaceClass

A Kubernetes controller that gives namespaces a **class**. A cluster admin defines a
`NamespaceClass`: a list of resources (NetworkPolicies, ServiceAccounts, or any other
namespaced kind). A user labels a Namespace with a class name, and the controller creates
those resources in it and keeps them in sync:

- **Updating a class** updates, adds or deletes the resources in every namespace that uses it.
- **Switching a namespace's class** adds the new class's resources and deletes the old ones.
  Resources that both classes share are kept in place, never deleted and re-created.

```yaml
apiVersion: namespaceclass.akuity.io/v1alpha1
kind: NamespaceClass
metadata:
  name: public-network
spec:
  resources:
  - template:
      apiVersion: networking.k8s.io/v1
      kind: NetworkPolicy
      metadata:
        name: allow-world
      spec:
        podSelector: {}
        policyTypes: [Ingress]
        ingress: [{}]
  - template:
      apiVersion: v1
      kind: ServiceAccount
      metadata:
        name: ci-bot
---
apiVersion: v1
kind: Namespace
metadata:
  name: web-portal
  labels:
    namespaceclass.akuity.io/name: public-network
```

## Quick start

Prerequisites: Docker, Go, kubectl and kind (`hack/bootstrap.sh` installs them on macOS and
creates a 3-node kind cluster named `akuity`).

```sh
hack/bootstrap.sh                                   # tools + kind cluster

# Build, load and deploy the controller
make docker-build IMG=namespaceclass-controller:dev
kind load docker-image namespaceclass-controller:dev --name akuity
make deploy IMG=namespaceclass-controller:dev
kubectl -n akuity-system rollout status deployment/akuity-controller-manager
```

Or run it locally against your current kubeconfig: `make install && make run`.

### Try it

```sh
# Admin: create two classes (public-network, internal-network)
kubectl apply -k config/samples/

# User: create a namespace of class public-network
kubectl create namespace web-portal
kubectl label namespace web-portal namespaceclass.akuity.io/name=public-network
kubectl get networkpolicy,serviceaccount -n web-portal
# networkpolicy/allow-world, serviceaccount/ci-bot

# User: switch it to internal-network
kubectl label namespace web-portal namespaceclass.akuity.io/name=internal-network --overwrite
kubectl get networkpolicy,serviceaccount -n web-portal
# networkpolicy/vpn-only, serviceaccount/ci-bot (same object), allow-world is gone

# What the controller created in a namespace
kubectl get namespace web-portal \
  -o jsonpath='{.metadata.annotations.namespaceclass\.akuity\.io/inventory}'

# Events (a Namespace is cluster-scoped, so its Events are stored in "default")
kubectl get events -n default --field-selector involvedObject.name=web-portal
```

## How it works

![NamespaceClass high-level design](docs/architecture.png)

One controller watches **Namespaces** and **NamespaceClasses**. A change to a class
re-queues every namespace labeled with it. Each reconcile of a namespace:

1. Reads the **inventory**: an annotation on the Namespace listing what the controller
   created there last time (`apiVersion`, `kind`, `name`).
2. Works out the **desired** resources: the templates of the labeled class, or none if
   the label is missing or the class doesn't exist.
3. **Applies** each desired resource with Server-Side Apply, in the namespace, with a
   `namespaceclass.akuity.io/managed-by` label.
4. **Prunes** what is in the inventory but no longer desired, but only objects that still
   carry the managed-by label.
5. **Saves** the new inventory on the Namespace (a merge patch, sent only if it changed).

Failures are collected rather than stopping the loop: the remaining resources are still
handled, Warning Events are recorded on the Namespace, and the reconcile returns an error
so it is retried with backoff.

## Design decisions

| Decision | Why |
|---|---|
| **Inline templates** of any kind (`runtime.RawExtension` with `EmbeddedResource` and `PreserveUnknownFields`) | New kinds and CRDs work with no change to the API or the code. The API server still requires `apiVersion`, `kind` and `metadata` |
| A **wrapper** around each template (`resources[].template`) | Room for per-resource options later (e.g. a deletion policy) without breaking the API |
| A **cluster-scoped** NamespaceClass | A class is a cluster-wide policy set by admins, not something a namespace owns |
| The **controller sets the namespace** of each template | One class is used by many namespaces |
| **Server-Side Apply** with a field owner | One idempotent call creates or updates. Fields set by others (users, other controllers) are left alone, and the controller's own fields are restored if changed |
| An **inventory annotation on the Namespace** | Kubernetes cannot list "every kind" in one call, so finding the controller's objects by label would take one LIST per kind. The inventory records exactly what was created, survives class switches and class deletion, and keeps each namespace's state in that namespace |
| Identity is **group/kind/name**, never the version | The same object is served at several versions (e.g. `autoscaling/v1` and `v2`). Including the version would make an upgraded template delete its own object |
| A **managed-by label** checked before every delete | The controller never deletes an object it does not manage. Removing the label is also a way to keep an object |
| **No label, or a missing class → delete everything** | Declarative: no class means no class resources. Typos are better caught before the label is written (see Known weaknesses) |
| **Never delete when unsure** | Transient errors are retried, never treated as "gone". If any template can't be parsed, nothing is pruned that round. A failed delete stays in the inventory so it is retried |
| Unknown kinds count as gone when pruning | A kind the API server doesn't serve can't have objects; otherwise the prune would retry forever |
| **Events** on the Namespace, no Event for a successful apply | Users and admins can see failures without reading controller logs, without noise on every reconcile |
| **RBAC: a trimmed controller role + an aggregated allowlist** for child kinds | The controller can only manage kinds a cluster admin approved. Admins add kinds with a labeled ClusterRole, no code change (see `config/rbac/managed_resources_role.yaml`). Roles and RoleBindings are not allowlisted by default, because of RBAC escalation rules |

## Testing

```sh
make test
```

The tests run the real controller against envtest (a local API server and etcd) and
cover: creating resources, unlabeled namespaces, a class created after the label, in-place
updates, removing an item from a class, switching classes (shared resources keep their
UID), removing the label, a missing class, objects without the managed-by label, and
templates with an unknown kind.

## Known weaknesses and how I'd fix them

The controller does what the task asks, but some choices trade safety or visibility for
simplicity. These are the weak spots I know of, roughly in order of risk.

### Safety

| Weakness | What can go wrong | Fix |
|---|---|---|
| **Adopting existing objects.** Apply uses `ForceOwnership`, so if a namespace already has an object with the same kind and name as a template (e.g. a hand-made `ci-bot`), the controller takes it over and labels it as managed | When the class later drops that item, or the namespace switches class, the controller **deletes the user's original object** | Before the first apply, `Get` the object: if it exists, isn't in the inventory and has no managed-by label, don't touch it. Record a `Conflict` Event instead |
| **A label typo or a missing class deletes everything.** `publc-network` is treated as "no class" | One typo strips a namespace's NetworkPolicies | A **validating webhook** (or a `ValidatingAdmissionPolicy`) on Namespaces that rejects a class label naming a class that doesn't exist |
| **Deleting a NamespaceClass prunes every namespace using it** | An admin deleting the wrong class removes resources cluster-wide | A **finalizer** or a validating webhook on NamespaceClass that blocks deletion while namespaces still use it |
| **The inventory is an annotation** that anyone who can edit Namespaces can change | Entries removed by hand mean objects are never pruned (orphans); entries added by hand could target other objects (the managed-by check limits the damage) | A `ValidatingAdmissionPolicy` (CEL, no webhook server) that allows only the controller's ServiceAccount to change that annotation. Optionally, an occasional label-based sweep to find orphans |
| **Editing a NamespaceClass is powerful.** Its editor decides what the controller creates in every namespace of that class | A class editor can create any allowlisted kind cluster-wide, a confused-deputy risk | Keep NamespaceClass edit rights to cluster admins (the scaffolded editor/admin roles). For finer control, a per-class list of allowed kinds checked by a webhook |

### Correctness and validation

| Weakness | What can go wrong | Fix |
|---|---|---|
| **Templates are validated late.** The CRD only checks `apiVersion`, `kind` and `metadata`; typos in fields or kinds are accepted | The admin's mistake only shows up when the controller applies it, as Events on each namespace | A **validating webhook on NamespaceClass** that server-side dry-runs every template, rejects unknown or cluster-scoped kinds, and checks the kind is in the RBAC allowlist (a SubjectAccessReview for the controller's ServiceAccount) |
| **Permanent errors are retried forever.** An unknown kind or a forbidden kind is retried with backoff (up to ~16 minutes between attempts) | Wasted work and repeated Warning Events, with no "this will never work" signal | Classify errors: return `reconcile.TerminalError` for invalid, no-match and forbidden errors, and report them in a status condition instead of retrying |
| **Drift isn't detected right away.** Child objects aren't watched, because templates can be any kind | A child deleted or edited by hand is only restored on the namespace's next reconcile | A periodic resync (`RequeueAfter`), or watches started dynamically for the kinds used in templates |
| **Cluster-scoped kinds in templates** (e.g. a ClusterRole) aren't supported | The controller sets a namespace on them, so the apply fails | Reject them in the NamespaceClass webhook (above) |

### Visibility

| Weakness | What can go wrong | Fix |
|---|---|---|
| **Events are hard to find.** A Namespace is cluster-scoped, so its Events are stored in `default`, and `kubectl describe namespace` doesn't show them | Users don't see why their namespace isn't in sync | A **status condition on NamespaceClass** (`Ready`, `InvalidTemplate`, number of namespaces failing), visible with `kubectl get namespaceclass`. The `status.conditions` field is already in the API |
| **No metrics** of my own | No alerting on failing namespaces | Prometheus counters for applies, prunes and failures per class (the scaffold already serves controller-runtime's metrics) |

### Efficiency

| Weakness | What can go wrong | Fix |
|---|---|---|
| **One extra reconcile per change.** Writing the inventory annotation updates the Namespace, which triggers another reconcile (it does nothing and stops) | Twice the reconciles, harmless at small scale | An event filter (predicate) on Namespaces that ignores updates where only that annotation changed |
| **Every reconcile applies every template**, and prune lookups go straight to the API server (unstructured objects aren't cached) | Load grows with namespaces × templates; a class change re-applies to all its namespaces at once | Raise `MaxConcurrentReconciles` (safe: the workqueue never runs the same namespace twice at once), and skip applies when a hash of the class's templates hasn't changed since the last successful sync |

## Project layout

```
api/v1alpha1/namespaceclass_types.go         NamespaceClass API
internal/controller/namespace_controller.go  Reconcile: apply, prune, events, watches
internal/controller/inventory.go             Inventory annotation helpers
internal/controller/*_test.go                envtest tests
config/rbac/managed_resources_role.yaml      Aggregated allowlist for child kinds
config/samples/                              public-network and internal-network classes
hack/                                        kind cluster bootstrap
```

Scaffolded with [Kubebuilder](https://book.kubebuilder.io).

## License

Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
