package hostmapping

import (
	"errors"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// failingMapper fails every lookup with a discovery error that is not a
// no-match.
type failingMapper struct {
	meta.RESTMapper
}

var errDiscovery = errors.New("discovery unavailable")

func (failingMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errDiscovery
}

func TestIsServed(t *testing.T) {
	bmhGVK := bmov1alpha1.GroupVersion.WithKind("BareMetalHost")
	served := meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})
	served.Add(bmhGVK, meta.RESTScopeNamespace)

	tests := []struct {
		name    string
		mapper  meta.RESTMapper
		want    bool
		wantErr error
	}{
		{name: "served", mapper: served, want: true},
		{name: "not installed", mapper: meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})},
		{name: "discovery failure", mapper: failingMapper{}, wantErr: errDiscovery},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := IsServed(test.mapper, bmhGVK)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
			if got != test.want {
				t.Fatalf("IsServed = %v, want %v", got, test.want)
			}
		})
	}
}
