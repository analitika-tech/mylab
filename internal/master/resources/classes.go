package resources

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// ClassRef is a class that an object of a resource's latest revision
// names: an Ingress's IngressClass, or a PVC's or a StatefulSet's volume
// claim template's StorageClass (K8S-11).
type ClassRef struct {
	// Resource is the resource's name.
	Resource string
	// Kind, Namespace and Name are the object's.
	Kind, Namespace, Name string
	// ClassKind is IngressClass or StorageClass, and Class its name.
	ClassKind, Class string
}

// ClassRefs returns the classes that the latest revisions of the project's
// resources name, by resource name, then object, for the inventory's
// ingress_class_missing and storage_class_missing (K8S-11). A name with a
// variable in it isn't known before a deploy, and isn't one. It checks no
// permission: its callers have checked theirs.
func (s *Service) ClassRefs(ctx context.Context, projectID string) ([]ClassRef, error) {
	rows, err := s.db.Read().ProjectResourceDefaults(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("resources: the resources of the project %s: %w", projectID, err)
	}
	var out []ClassRef
	for _, r := range rows {
		rev, err := s.db.Read().LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{
			ProjectID: projectID, ResourceID: r.ID})
		if err != nil {
			return nil, fmt.Errorf("resources: the latest revision of %s: %w", r.Name, err)
		}
		out = append(out, classRefs(r.Name, r.Namespace, rev.Content)...)
	}
	slices.SortStableFunc(out, func(a, b ClassRef) int { return strings.Compare(a.Resource, b.Resource) })
	return out, nil
}

// classRefs returns the classes that the documents of a resource's file
// name, in its order, each object in its namespace, or the resource's
// default one. A document that doesn't decode names none: the file was
// valid when it was saved.
func classRefs(resource, namespace, content string) []ClassRef {
	var out []ClassRef
	dec := yaml.NewDecoder(bytes.NewReader([]byte(content)))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Spec struct {
				IngressClassName     string `yaml:"ingressClassName"`
				StorageClassName     string `yaml:"storageClassName"`
				VolumeClaimTemplates []struct {
					Spec struct {
						StorageClassName string `yaml:"storageClassName"`
					} `yaml:"spec"`
				} `yaml:"volumeClaimTemplates"`
			} `yaml:"spec"`
		}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			return out
		}
		ref := func(classKind, class string) {
			if class == "" || strings.Contains(class, "${") {
				return
			}
			ns := doc.Metadata.Namespace
			if ns == "" {
				ns = namespace
			}
			out = append(out, ClassRef{Resource: resource, Kind: doc.Kind, Namespace: ns,
				Name: doc.Metadata.Name, ClassKind: classKind, Class: class})
		}
		switch doc.Kind {
		case "Ingress":
			ref("IngressClass", doc.Spec.IngressClassName)
		case "PersistentVolumeClaim":
			ref("StorageClass", doc.Spec.StorageClassName)
		case "StatefulSet":
			for _, t := range doc.Spec.VolumeClaimTemplates {
				ref("StorageClass", t.Spec.StorageClassName)
			}
		}
	}
}
