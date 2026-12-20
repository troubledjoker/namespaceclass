package controller

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// inventoryAnnotation is the Namespace annotation where the controller records
// the objects it created there, so it can delete them when they are no longer desired.
const inventoryAnnotation = "namespaceclass.akuity.io/inventory"

// managedByLabel marks every object the controller creates, so it can check an
// object is its own before deleting it.
const managedByLabel = "namespaceclass.akuity.io/managed-by"

// fieldOwner is the Server-Side Apply field manager name, also used as the
// value of managedByLabel.
const fieldOwner = "namespaceclass-controller"

// inventoryEntry identifies one object the controller created in a Namespace.
type inventoryEntry struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// key returns the identity of the entry (group/kind/name), ignoring the API version,
// so the same object served at different versions is treated as one.
func (e inventoryEntry) key() string {
	group := e.APIVersion
	if gv, err := schema.ParseGroupVersion(group); err == nil {
		group = gv.Group
	}
	return group + "/" + e.Kind + "/" + e.Name
}

// readInventory returns the inventory recorded on the Namespace, or nil if there is none.
func readInventory(ns *corev1.Namespace) ([]inventoryEntry, error) {
	value, ok := ns.Annotations[inventoryAnnotation]
	if !ok {
		return nil, nil
	}

	var entries []inventoryEntry
	if err := json.Unmarshal([]byte(value), &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// writeInventory stores the inventory on the Namespace object in memory.
// The caller must still update the Namespace in the cluster.
func writeInventory(ns *corev1.Namespace, entries []inventoryEntry) error {
	if len(entries) == 0 {
		delete(ns.Annotations, inventoryAnnotation)
		return nil
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if ns.Annotations == nil {
		ns.Annotations = make(map[string]string)
	}
	ns.Annotations[inventoryAnnotation] = string(data)
	return nil
}
