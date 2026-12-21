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

	namespaceclassv1alpha1 "github.com/haimschlesinger/namespaceclass/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/recorder"
)

// NamespaceReconciler reconciles a Namespace object
type NamespaceReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder recorder.EventRecorder
}

// Namespaces: watch them, and patch the inventory annotation.
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;patch
// Permissions for the resources created from templates are not set here: they
// come from the aggregated ClusterRole in config/rbac/managed_resources_role.yaml.
// +kubebuilder:rbac:groups=namespaceclass.akuity.io,resources=namespaceclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile makes a Namespace's resources match its NamespaceClass: it applies
// every template of the class into the Namespace.
func (r *NamespaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var ns *corev1.Namespace
	if err := r.Get(ctx, req.NamespacedName, ns); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	currentInventory, err := readInventory(ns)
	if err != nil {
		log.Error(err, "Failed to read inventory, skipping prune")
	}

	var errs []error
	canPrune := true
	desiredInventory := make([]inventoryEntry, 0)
	keep := make(map[string]bool)

	templates, err := r.namespaceClassTemplates(ctx, ns)
	if err != nil {
		return ctrl.Result{}, err
	}

	for i, item := range templates {
		obj, err := buildObject(ns, item)
		if err != nil {
			log.Error(err, "Failed to parse resource template", "index", i)
			r.Recorder.Eventf(ns, nil, corev1.EventTypeWarning, "InvalidTemplate", "Parse",
				"NamespaceClass %q template %d is invalid, skipping prune: %v", ns.Labels[namespaceclassv1alpha1.NamespaceClassLabel], i, err)
			errs = append(errs, err)
			canPrune = false
			continue
		}
		log.V(1).Info("Parsed template", "kind", obj.GetKind(), "resource", obj.GetName())

		entry := inventoryEntry{
			APIVersion: obj.GetAPIVersion(),
			Kind:       obj.GetKind(),
			Name:       obj.GetName(),
		}

		desiredInventory = append(desiredInventory, entry)
		keep[entry.key()] = true

		if err := r.Apply(ctx,
			client.ApplyConfigurationFromUnstructured(obj),
			client.FieldOwner(FieldOwner),
			client.ForceOwnership,
		); err != nil {
			log.Error(err, "Failed to apply resource", "kind", obj.GetKind(), "resource", obj.GetName())
			r.Recorder.Eventf(ns, nil, corev1.EventTypeWarning, "ApplyFailed", "Apply",
				"Failed to apply %s/%s: %v", obj.GetKind(), obj.GetName(), err)
			errs = append(errs, err)
			continue
		}
		log.Info("Applied resource", "kind", obj.GetKind(), "resource", obj.GetName())
	}

	remaining, pruneErrs := r.prune(ctx, ns, currentInventory, keep, canPrune)
	desiredInventory = append(desiredInventory, remaining...)
	errs = append(errs, pruneErrs...)

	if err := r.saveInventory(ctx, ns, desiredInventory); err != nil {
		return ctrl.Result{}, err
	}

	if len(errs) > 0 {
		return ctrl.Result{}, errors.Join(errs...)
	}
	return ctrl.Result{}, nil
}

// namespaceClassTemplates returns the templates of the Namespace's class: none when the
// Namespace has no class label or the class doesn't exist. An error means the
// class couldn't be read, so nothing must be deleted.
func (r *NamespaceReconciler) namespaceClassTemplates(ctx context.Context, ns *corev1.Namespace) ([]namespaceclassv1alpha1.ResourceTemplate, error) {
	log := logf.FromContext(ctx)
	var templates []namespaceclassv1alpha1.ResourceTemplate
	className, ok := ns.Labels[namespaceclassv1alpha1.NamespaceClassLabel]
	if !ok {
		log.V(1).Info("Namespace has no class label")
	} else {
		var nsc namespaceclassv1alpha1.NamespaceClass
		if err := r.Get(ctx, client.ObjectKey{Name: className}, &nsc); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
			log.Info("NamespaceClass not found", "class", className)
			r.Recorder.Eventf(ns, nil, corev1.EventTypeWarning, "ClassNotFound", "Reconcile",
				"NamespaceClass %q not found, removing managed resources", className)
		} else {
			log.Info("Found NamespaceClass", "class", className, "resources", len(nsc.Spec.Resources))
			templates = nsc.Spec.Resources
		}
	}
	return templates, nil
}

// namespacesForClass maps a NamespaceClass to reconcile requests for every
// Namespace labeled with that class, so a class change re-syncs its namespaces.
func (r *NamespaceReconciler) namespacesForClass(ctx context.Context, obj client.Object) []reconcile.Request {
	log := logf.FromContext(ctx)
	var list corev1.NamespaceList
	if err := r.List(ctx, &list, client.MatchingLabels{
		namespaceclassv1alpha1.NamespaceClassLabel: obj.GetName(),
	}); err != nil {
		log.Error(err, "Failed to list Namespaces for NamespaceClass", "class", obj.GetName())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for _, item := range list.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Name: item.Name},
		})
	}
	return requests
}

// buildObject turns one template into the object to apply in the Namespace:
// it sets the namespace and adds the managed-by label.
func buildObject(ns *corev1.Namespace, item namespaceclassv1alpha1.ResourceTemplate) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON(item.Template.Raw); err != nil {
		return nil, err
	}

	obj.SetNamespace(ns.Name)
	labels := obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	labels[managedByLabel] = FieldOwner
	obj.SetLabels(labels)
	return obj, nil
}

// prune deletes the objects in previous that are no longer desired (not in keep)
// and still carry the managed-by label. It returns the entries that must stay in
// the inventory (deletions that failed, or everything when canPrune is false).
func (r *NamespaceReconciler) prune(ctx context.Context, ns *corev1.Namespace,
	currentInventory []inventoryEntry, keep map[string]bool, canPrune bool) ([]inventoryEntry, []error) {
	log := logf.FromContext(ctx)
	var remaining []inventoryEntry
	var errs []error
	for _, item := range currentInventory {
		if keep[item.key()] {
			continue
		}
		if !canPrune {
			remaining = append(remaining, item)
			continue
		}

		u := &unstructured.Unstructured{}
		u.SetAPIVersion(item.APIVersion)
		u.SetKind(item.Kind)

		if err := r.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: item.Name}, u); err != nil {
			// NotFound: the object is gone. NoMatch: its kind no longer exists
			// (e.g. a typo or a removed CRD), so no such object can exist.
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				continue
			}
			log.Error(err, "Failed to get resource", "kind", item.Kind, "resource", item.Name)
			r.Recorder.Eventf(ns, nil, corev1.EventTypeWarning, "PruneFailed", "Delete",
				"Failed to get %s/%s for pruning: %v", item.Kind, item.Name, err)
			errs = append(errs, err)
			remaining = append(remaining, item)
			continue
		}

		if u.GetLabels()[managedByLabel] != FieldOwner {
			continue
		}

		if err := r.Delete(ctx, u); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			log.Error(err, "Failed to delete resource", "kind", item.Kind, "resource", item.Name)
			r.Recorder.Eventf(ns, nil, corev1.EventTypeWarning, "PruneFailed", "Delete",
				"Failed to delete %s/%s: %v", item.Kind, item.Name, err)
			errs = append(errs, err)
			remaining = append(remaining, item)
			continue
		}
		log.Info("Deleted resource", "kind", item.Kind, "resource", item.Name)
		r.Recorder.Eventf(ns, nil, corev1.EventTypeNormal, "Pruned", "Delete",
			"Deleted %s/%s, no longer in NamespaceClass", item.Kind, item.Name)
	}
	return remaining, errs
}

// saveInventory records entries on the Namespace with a merge patch. Nothing is
// sent when the inventory didn't change.
func (r *NamespaceReconciler) saveInventory(ctx context.Context, ns *corev1.Namespace, entries []inventoryEntry) error {
	patched := ns.DeepCopy()
	if err := writeInventory(patched, entries); err != nil {
		return err
	}
	return r.Patch(ctx, patched, client.MergeFrom(ns))
}

// SetupWithManager sets up the controller with the Manager.
func (r *NamespaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Namespace{}).
		Watches(&namespaceclassv1alpha1.NamespaceClass{},
			handler.EnqueueRequestsFromMapFunc(r.namespacesForClass)).
		Named("namespace").
		Complete(r)
}
