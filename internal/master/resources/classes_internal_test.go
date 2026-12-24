package resources

import (
	"slices"
	"testing"
)

// The classes that a file's Ingresses, PVCs and StatefulSets' volume claim
// templates name; a name with a variable isn't one (K8S-11).
func TestClassRefs(t *testing.T) {
	content := `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop}
spec: {ingressClassName: nginx}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: "${CLASS}"}
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  volumeClaimTemplates:
    - spec: {storageClassName: fast}
    - spec: {}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
`
	want := []ClassRef{
		{Resource: "web", Kind: "Ingress", Namespace: "shop", Name: "web", ClassKind: "IngressClass", Class: "nginx"},
		{Resource: "web", Kind: "StatefulSet", Namespace: "default", Name: "db", ClassKind: "StorageClass", Class: "fast"},
	}
	if got := classRefs("web", "default", content); !slices.Equal(got, want) {
		t.Errorf("classRefs = %+v, want %+v", got, want)
	}
	if got := classRefs("web", "shop", "kind: [\n"); got != nil {
		t.Errorf("a file that doesn't decode names %+v", got)
	}
}
