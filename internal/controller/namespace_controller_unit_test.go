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
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	namespaceclassv1alpha1 "github.com/haimschlesinger/namespaceclass/api/v1alpha1"
)

// Unit tests for the failure paths that envtest can't trigger on demand (the
// API server failing). They use a fake client whose calls can be made to fail.

var errAPI = errors.New("API server unavailable")

const testNamespace = "shop"

// fakeReconciler returns a reconciler over a fake client holding objs, whose
// calls go through funcs (to inject failures), and its event recorder.
func fakeReconciler(funcs interceptor.Funcs, objs ...client.Object) (*NamespaceReconciler, *events.FakeRecorder) {
	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithInterceptorFuncs(funcs).
		Build()
	rec := events.NewFakeRecorder(10)
	return &NamespaceReconciler{Client: c, Scheme: scheme.Scheme, Recorder: rec}, rec
}

func reconcileRequest(namespace string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: namespace}}
}

func managedServiceAccount(namespace, name string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Namespace: namespace,
		Name:      name,
		Labels:    map[string]string{managedByLabel: FieldOwner},
	}}
}

var (
	oldBot      = inventoryEntry{APIVersion: "v1", Kind: kindServiceAccount, Name: "old-bot"}
	testNs      = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace}}
	nothingKept = map[string]bool{}
)

var _ = Describe("prune", func() {

	It("keeps tracking an object it failed to get, and reports it", func() {
		r, rec := fakeReconciler(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return errAPI
			},
		})

		remaining, errs := r.prune(context.Background(), testNs, []inventoryEntry{oldBot}, nothingKept, true)

		Expect(remaining).To(ConsistOf(oldBot))
		Expect(errs).To(ConsistOf(errAPI))
		Expect(rec.Events).To(Receive(ContainSubstring("PruneFailed")))
	})

	It("keeps tracking an object it failed to delete, and reports it", func() {
		r, rec := fakeReconciler(interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return errAPI
			},
		}, managedServiceAccount(testNamespace, "old-bot"))

		remaining, errs := r.prune(context.Background(), testNs, []inventoryEntry{oldBot}, nothingKept, true)

		Expect(remaining).To(ConsistOf(oldBot))
		Expect(errs).To(ConsistOf(errAPI))
		Expect(rec.Events).To(Receive(ContainSubstring("PruneFailed")))
	})

	It("deletes nothing and carries everything forward when pruning is off", func() {
		r, _ := fakeReconciler(interceptor.Funcs{}, managedServiceAccount(testNamespace, "old-bot"))

		remaining, errs := r.prune(context.Background(), testNs, []inventoryEntry{oldBot}, nothingKept, false)

		Expect(remaining).To(ConsistOf(oldBot))
		Expect(errs).To(BeEmpty())
		Expect(r.Get(context.Background(),
			client.ObjectKey{Namespace: testNamespace, Name: "old-bot"}, &corev1.ServiceAccount{})).To(Succeed())
	})

	It("deletes a managed object that is no longer desired", func() {
		r, rec := fakeReconciler(interceptor.Funcs{}, managedServiceAccount(testNamespace, "old-bot"))

		remaining, errs := r.prune(context.Background(), testNs, []inventoryEntry{oldBot}, nothingKept, true)

		Expect(remaining).To(BeEmpty())
		Expect(errs).To(BeEmpty())
		Expect(rec.Events).To(Receive(ContainSubstring("Pruned")))
	})
})

var _ = Describe("Reconcile failures", func() {

	It("returns the error and deletes nothing when the class can't be read", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   testNamespace,
			Labels: map[string]string{namespaceclassv1alpha1.NamespaceClassLabel: "public-network"},
		}}
		r, _ := fakeReconciler(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*namespaceclassv1alpha1.NamespaceClass); ok {
					return errAPI
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}, ns)

		_, err := r.Reconcile(context.Background(), reconcileRequest(testNamespace))

		Expect(err).To(MatchError(errAPI))
	})

	It("returns the error when the inventory can't be saved", func() {
		r, _ := fakeReconciler(interceptor.Funcs{
			Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				return errAPI
			},
		})

		err := r.saveInventory(context.Background(), testNs.DeepCopy(), []inventoryEntry{oldBot})

		Expect(err).To(MatchError(errAPI))
	})

	It("enqueues nothing when namespaces can't be listed", func() {
		r, _ := fakeReconciler(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errAPI
			},
		})

		requests := r.namespacesForClass(context.Background(),
			&namespaceclassv1alpha1.NamespaceClass{ObjectMeta: metav1.ObjectMeta{Name: "public-network"}})

		Expect(requests).To(BeEmpty())
	})
})
