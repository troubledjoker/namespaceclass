/*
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
*/

package controller

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	namespaceclassv1alpha1 "github.com/haimschlesinger/namespaceclass/api/v1alpha1"
)

// Every test uses its own namespaces and classes (envtest has no namespace
// controller, so namespaces are never really deleted and can't be reused).
var nameCounter atomic.Int64

func uniqueName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, nameCounter.Add(1))
}

// --- Templates -----------------------------------------------------------

// Field names shared by every template.
const (
	fieldAPIVersion = "apiVersion"
	fieldKind       = "kind"
	fieldMetadata   = "metadata"
	fieldName       = "name"

	kindServiceAccount = "ServiceAccount"
)

// template turns a map into a NamespaceClass resource template.
func template(obj map[string]any) namespaceclassv1alpha1.ResourceTemplate {
	raw, err := json.Marshal(obj)
	Expect(err).NotTo(HaveOccurred())
	return namespaceclassv1alpha1.ResourceTemplate{Template: runtime.RawExtension{Raw: raw}}
}

func serviceAccountTemplate(name string) namespaceclassv1alpha1.ResourceTemplate {
	return template(map[string]any{
		fieldAPIVersion: "v1",
		fieldKind:       kindServiceAccount,
		fieldMetadata:   map[string]any{fieldName: name},
	})
}

// networkPolicyTemplate allows ingress on a single port.
func networkPolicyTemplate(name string, port int) namespaceclassv1alpha1.ResourceTemplate {
	return template(map[string]any{
		fieldAPIVersion: "networking.k8s.io/v1",
		fieldKind:       "NetworkPolicy",
		fieldMetadata:   map[string]any{fieldName: name},
		"spec": map[string]any{
			"podSelector": map[string]any{},
			"policyTypes": []string{"Ingress"},
			"ingress":     []any{map[string]any{"ports": []any{map[string]any{"port": port}}}},
		},
	})
}

// --- Actions (admin and user) ----------------------------------------------

// createClass: the admin creates a NamespaceClass.
func createClass(name string, resources ...namespaceclassv1alpha1.ResourceTemplate) {
	nsc := &namespaceclassv1alpha1.NamespaceClass{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       namespaceclassv1alpha1.NamespaceClassSpec{Resources: resources},
	}
	Expect(k8sClient.Create(ctx, nsc)).To(Succeed())
	DeferCleanup(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, nsc))).To(Succeed())
	})
}

// updateClass: the admin replaces the resources of a NamespaceClass.
func updateClass(name string, resources ...namespaceclassv1alpha1.ResourceTemplate) {
	nsc := &namespaceclassv1alpha1.NamespaceClass{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Name: name}, nsc)).To(Succeed())
	nsc.Spec.Resources = resources
	Expect(k8sClient.Update(ctx, nsc)).To(Succeed())
}

// createNamespace: the user creates a Namespace, labeled with class (if not empty).
func createNamespace(class string) string {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: uniqueName("ns")}}
	if class != "" {
		ns.Labels = map[string]string{namespaceclassv1alpha1.NamespaceClassLabel: class}
	}
	Expect(k8sClient.Create(ctx, ns)).To(Succeed())
	return ns.Name
}

// setClassLabel: the user switches the Namespace to class ("" removes the label).
func setClassLabel(namespace, class string) {
	ns := &corev1.Namespace{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Name: namespace}, ns)).To(Succeed())
	before := ns.DeepCopy()
	if class == "" {
		delete(ns.Labels, namespaceclassv1alpha1.NamespaceClassLabel)
	} else {
		if ns.Labels == nil {
			ns.Labels = map[string]string{}
		}
		ns.Labels[namespaceclassv1alpha1.NamespaceClassLabel] = class
	}
	Expect(k8sClient.Patch(ctx, ns, client.MergeFrom(before))).To(Succeed())
}

// --- Assertions --------------------------------------------------------------

func serviceAccount(namespace, name string) func() (*corev1.ServiceAccount, error) {
	return func() (*corev1.ServiceAccount, error) {
		sa := &corev1.ServiceAccount{}
		err := k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sa)
		return sa, err
	}
}

func networkPolicy(namespace, name string) func() (*networkingv1.NetworkPolicy, error) {
	return func() (*networkingv1.NetworkPolicy, error) {
		np := &networkingv1.NetworkPolicy{}
		err := k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, np)
		return np, err
	}
}

// isNotFound is for Eventually on a Get: succeeds once the object is gone.
func isNotFound(get func() error) func() bool {
	return func() bool { return apierrors.IsNotFound(get()) }
}

func saGone(namespace, name string) func() bool {
	return isNotFound(func() error { _, err := serviceAccount(namespace, name)(); return err })
}

func npGone(namespace, name string) func() bool {
	return isNotFound(func() error { _, err := networkPolicy(namespace, name)(); return err })
}

// inventoryKeys returns the identity keys (group/kind/name) recorded on the
// Namespace, or nil if there is no inventory annotation.
func inventoryKeys(namespace string) func() ([]string, error) {
	return func() ([]string, error) {
		ns := &corev1.Namespace{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Name: namespace}, ns); err != nil {
			return nil, err
		}
		entries, err := readInventory(ns)
		if err != nil {
			return nil, err
		}
		var keys []string
		for _, e := range entries {
			keys = append(keys, e.key())
		}
		return keys, nil
	}
}

func hasInventoryAnnotation(namespace string) func() (bool, error) {
	return func() (bool, error) {
		ns := &corev1.Namespace{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Name: namespace}, ns); err != nil {
			return false, err
		}
		_, ok := ns.Annotations[inventoryAnnotation]
		return ok, nil
	}
}

const (
	saKey = "/ServiceAccount/"
	npKey = "networking.k8s.io/NetworkPolicy/"
)

// --- Tests -------------------------------------------------------------------

var _ = Describe("Namespace Controller", func() {

	It("creates the class resources in a labeled namespace", func() {
		class := uniqueName("class")
		createClass(class, networkPolicyTemplate("allow-web", 80), serviceAccountTemplate("ci-bot"))

		ns := createNamespace(class)

		By("creating every template, labeled as managed by the controller")
		Eventually(networkPolicy(ns, "allow-web")).Should(
			HaveField("ObjectMeta.Labels", HaveKeyWithValue(managedByLabel, FieldOwner)))
		Eventually(serviceAccount(ns, "ci-bot")).Should(
			HaveField("ObjectMeta.Labels", HaveKeyWithValue(managedByLabel, FieldOwner)))

		By("recording both in the inventory annotation")
		Eventually(inventoryKeys(ns)).Should(ConsistOf(npKey+"allow-web", saKey+"ci-bot"))
	})

	It("leaves an unlabeled namespace alone", func() {
		ns := createNamespace("")

		Consistently(hasInventoryAnnotation(ns), 2*time.Second).Should(BeFalse())
	})

	It("creates the resources once a missing class is created", func() {
		class := uniqueName("class")
		ns := createNamespace(class) // the class doesn't exist yet

		Consistently(saGone(ns, "ci-bot"), time.Second).Should(BeTrue())

		By("the admin creating the class")
		createClass(class, serviceAccountTemplate("ci-bot"))

		Eventually(saGone(ns, "ci-bot")).Should(BeFalse())
	})

	It("updates resources in place when a template changes", func() {
		class := uniqueName("class")
		createClass(class, networkPolicyTemplate("allow-web", 80))
		ns := createNamespace(class)

		port := func() (int, error) {
			np, err := networkPolicy(ns, "allow-web")()
			if err != nil {
				return 0, err
			}
			return np.Spec.Ingress[0].Ports[0].Port.IntValue(), nil
		}
		Eventually(port).Should(Equal(80))
		np, err := networkPolicy(ns, "allow-web")()
		Expect(err).NotTo(HaveOccurred())

		By("the admin changing the port to 443")
		updateClass(class, networkPolicyTemplate("allow-web", 443))

		Eventually(port).Should(Equal(443))
		Expect(networkPolicy(ns, "allow-web")()).To(
			HaveField("ObjectMeta.UID", Equal(np.UID)), "updated in place, not re-created")
	})

	It("deletes a resource removed from the class", func() {
		class := uniqueName("class")
		createClass(class, networkPolicyTemplate("allow-web", 80), serviceAccountTemplate("ci-bot"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(2))

		By("the admin removing the ServiceAccount from the class")
		updateClass(class, networkPolicyTemplate("allow-web", 80))

		Eventually(saGone(ns, "ci-bot")).Should(BeTrue())
		Eventually(inventoryKeys(ns)).Should(ConsistOf(npKey + "allow-web"))
		Expect(npGone(ns, "allow-web")()).To(BeFalse())
	})

	It("switches classes: adds new, deletes old, keeps shared resources", func() {
		public := uniqueName("public")
		internal := uniqueName("internal")
		createClass(public, networkPolicyTemplate("allow-world", 80), serviceAccountTemplate("ci-bot"))
		createClass(internal, networkPolicyTemplate("vpn-only", 443), serviceAccountTemplate("ci-bot"))

		ns := createNamespace(public)
		Eventually(inventoryKeys(ns)).Should(HaveLen(2))
		sa, err := serviceAccount(ns, "ci-bot")()
		Expect(err).NotTo(HaveOccurred())

		By("the user switching the namespace to the internal class")
		setClassLabel(ns, internal)

		Eventually(npGone(ns, "vpn-only")).Should(BeFalse())
		Eventually(npGone(ns, "allow-world")).Should(BeTrue())
		Eventually(inventoryKeys(ns)).Should(ConsistOf(npKey+"vpn-only", saKey+"ci-bot"))
		Expect(serviceAccount(ns, "ci-bot")()).To(
			HaveField("ObjectMeta.UID", Equal(sa.UID)), "shared resource kept, not re-created")
	})

	It("deletes everything when the class label is removed", func() {
		class := uniqueName("class")
		createClass(class, networkPolicyTemplate("allow-web", 80), serviceAccountTemplate("ci-bot"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(2))

		By("the user removing the class label")
		setClassLabel(ns, "")

		Eventually(npGone(ns, "allow-web")).Should(BeTrue())
		Eventually(saGone(ns, "ci-bot")).Should(BeTrue())
		Eventually(hasInventoryAnnotation(ns)).Should(BeFalse())
	})

	It("deletes everything when the label points to a class that doesn't exist", func() {
		class := uniqueName("class")
		createClass(class, serviceAccountTemplate("ci-bot"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(1))

		By("the user pointing the namespace at a missing class")
		setClassLabel(ns, uniqueName("missing"))

		Eventually(saGone(ns, "ci-bot")).Should(BeTrue())
		Eventually(hasInventoryAnnotation(ns)).Should(BeFalse())
	})

	It("never deletes an object without the managed-by label", func() {
		class := uniqueName("class")
		createClass(class, serviceAccountTemplate("ci-bot"), serviceAccountTemplate("keep-me"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(2))

		By("someone removing the managed-by label from keep-me")
		sa, err := serviceAccount(ns, "keep-me")()
		Expect(err).NotTo(HaveOccurred())
		before := sa.DeepCopy()
		delete(sa.Labels, managedByLabel)
		Expect(k8sClient.Patch(ctx, sa, client.MergeFrom(before))).To(Succeed())

		By("the admin removing keep-me from the class")
		updateClass(class, serviceAccountTemplate("ci-bot"))

		By("dropping it from the inventory without deleting it")
		Eventually(inventoryKeys(ns)).Should(ConsistOf(saKey + "ci-bot"))
		Consistently(saGone(ns, "keep-me"), 2*time.Second).Should(BeFalse())
	})

	It("doesn't get stuck pruning a kind that doesn't exist", func() {
		broken := uniqueName("broken")
		valid := uniqueName("valid")
		createClass(broken,
			template(map[string]any{
				fieldAPIVersion: "v1",
				fieldKind:       "NotARealKind",
				fieldMetadata:   map[string]any{fieldName: "oops"},
			}),
			serviceAccountTemplate("ci-bot"))
		createClass(valid, serviceAccountTemplate("ci-bot"))

		ns := createNamespace(broken)

		By("still applying the valid template and recording the broken one")
		Eventually(saGone(ns, "ci-bot")).Should(BeFalse())
		Eventually(inventoryKeys(ns)).Should(ConsistOf("/NotARealKind/oops", saKey+"ci-bot"))

		By("the user switching to a valid class")
		setClassLabel(ns, valid)

		Eventually(inventoryKeys(ns)).Should(ConsistOf(saKey + "ci-bot"))
	})

	It("forgets a removed resource that was already deleted by hand", func() {
		class := uniqueName("class")
		createClass(class, serviceAccountTemplate("ci-bot"), serviceAccountTemplate("old-bot"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(2))

		By("someone deleting old-bot by hand")
		sa, err := serviceAccount(ns, "old-bot")()
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Delete(ctx, sa)).To(Succeed())

		By("the admin removing old-bot from the class")
		updateClass(class, serviceAccountTemplate("ci-bot"))

		Eventually(inventoryKeys(ns)).Should(ConsistOf(saKey + "ci-bot"))
	})

	It("repairs a corrupt inventory annotation without pruning", func() {
		class := uniqueName("class")
		createClass(class, serviceAccountTemplate("ci-bot"))
		ns := createNamespace(class)
		Eventually(inventoryKeys(ns)).Should(HaveLen(1))

		By("someone writing garbage into the inventory annotation")
		obj := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: ns}, obj)).To(Succeed())
		before := obj.DeepCopy()
		obj.Annotations[inventoryAnnotation] = "not json"
		Expect(k8sClient.Patch(ctx, obj, client.MergeFrom(before))).To(Succeed())

		By("the controller rewriting it from the class, keeping the resources")
		Eventually(inventoryKeys(ns)).Should(ConsistOf(saKey + "ci-bot"))
		Expect(saGone(ns, "ci-bot")()).To(BeFalse())
	})
})
