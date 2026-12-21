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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
)

// Unit tests for the inventory helpers: pure functions, no API server needed.
var _ = Describe("Inventory", func() {

	It("ignores the API version in an entry's identity", func() {
		v1 := inventoryEntry{APIVersion: "autoscaling/v1", Kind: "HorizontalPodAutoscaler", Name: "web"}
		v2 := inventoryEntry{APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler", Name: "web"}
		Expect(v1.key()).To(Equal("autoscaling/HorizontalPodAutoscaler/web"))
		Expect(v1.key()).To(Equal(v2.key()))
	})

	It("uses an empty group for core kinds", func() {
		e := inventoryEntry{APIVersion: "v1", Kind: kindServiceAccount, Name: "ci-bot"}
		Expect(e.key()).To(Equal("/ServiceAccount/ci-bot"))
	})

	It("round-trips entries through the annotation", func() {
		ns := &corev1.Namespace{}
		entries := []inventoryEntry{
			{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Name: "allow-world"},
			{APIVersion: "v1", Kind: kindServiceAccount, Name: "ci-bot"},
		}
		Expect(writeInventory(ns, entries)).To(Succeed())
		Expect(readInventory(ns)).To(Equal(entries))
	})

	It("returns no entries when there is no annotation", func() {
		Expect(readInventory(&corev1.Namespace{})).To(BeEmpty())
	})

	It("returns an error for a corrupt annotation", func() {
		ns := &corev1.Namespace{}
		ns.Annotations = map[string]string{inventoryAnnotation: "not json"}
		_, err := readInventory(ns)
		Expect(err).To(HaveOccurred())
	})

	It("removes the annotation for an empty inventory, keeping other annotations", func() {
		ns := &corev1.Namespace{}
		ns.Annotations = map[string]string{inventoryAnnotation: "[]", "other": "kept"}
		Expect(writeInventory(ns, nil)).To(Succeed())
		Expect(ns.Annotations).NotTo(HaveKey(inventoryAnnotation))
		Expect(ns.Annotations).To(HaveKeyWithValue("other", "kept"))
	})
})
