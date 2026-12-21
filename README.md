# NamespaceClass

A controller that lets admins define classes of namespaces. A `NamespaceClass` holds a list
of resource templates of any kind. Label a Namespace with
`namespaceclass.akuity.io/name: <class>` and the controller creates those resources in it
and keeps them in sync when the class is updated or the namespace switches to another class.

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
```

## Design

![NamespaceClass high-level design](docs/architecture.png)

The controller watches Namespaces and NamespaceClasses. For each namespace it compares the
class (what should exist) with an inventory annotation on the Namespace (what it created
before), applies what's missing with server-side apply, and deletes what's left over.
It only deletes objects carrying its `managed-by` label.

## Running it

```sh
hack/bootstrap.sh    # tools + kind cluster "akuity"

make docker-build IMG=namespaceclass-controller:dev
kind load docker-image namespaceclass-controller:dev --name akuity
make deploy IMG=namespaceclass-controller:dev

kubectl apply -k config/samples/
kubectl create namespace web-portal
kubectl label namespace web-portal namespaceclass.akuity.io/name=public-network
kubectl get networkpolicy,serviceaccount -n web-portal
```

Tests: `make test`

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
