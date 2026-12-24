package kubernetes

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// k3sCorefile is k3s's Corefile, its kubernetes plugin's first zone the
// cluster's domain.
const k3sCorefile = `.:53 {
    errors
    health
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
      pods insecure
      fallthrough in-addr.arpa ip6.arpa
    }
    hosts /etc/coredns/NodeHosts {
      ttl 60
      reload 15s
      fallthrough
    }
    prometheus :9153
    forward . /etc/resolv.conf
    cache 30
    loop
    reload
    loadbalance
    import /etc/coredns/custom/*.override
}
import /etc/coredns/custom/*.server
`

// The cluster's domain is the first zone of the Corefile's kubernetes
// plugin that isn't a reverse one, in lower case, without its trailing
// dot; none without the plugin, a zone, or a valid one.
func TestCorefileDomain(t *testing.T) {
	for corefile, want := range map[string]string{
		k3sCorefile: "cluster.local",
		".:53 {\n  kubernetes lab.internal. in-addr.arpa ip6.arpa {\n  }\n}\n": "lab.internal",
		".:53 {\n  kubernetes in-addr.arpa ip6.arpa Lab.Example {\n  }\n}\n":   "lab.example",
		".:53 {\n\tkubernetes 10.in-addr.arpa cluster.local\n}\n":              "cluster.local",
		".:53 {\n  kubernetes {\n    pods insecure\n  }\n}\n":                  "",
		".:53 {\n  # kubernetes old.local in-addr.arpa {\n}\n":                 "",
		".:53 {\n  kubernetes {$DOMAIN} in-addr.arpa {\n  }\n}\n":              "",
		".:53 {\n  forward . /etc/resolv.conf\n}\n":                            "",
		"": "",
	} {
		if got := corefileDomain(corefile); got != want {
			t.Errorf("corefileDomain(%q) = %q, want %q", corefile, got, want)
		}
	}
}

// coreDNS returns kube-system's ConfigMap name, with the Corefile.
func coreDNS(name, corefile string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: coreDNSNamespace},
		Data: map[string]string{corefileKey: corefile}}
}

// A tree carries the cluster's domain, from CoreDNS's ConfigMap, or
// another's of kube-system with a Corefile, such as RKE2's; read once for
// the trees of domainFor, and again only after it; while it can't be read,
// none, then what the last read read; read again after domainRetry.
func TestClusterDomain(t *testing.T) {
	custom := ".:53 {\n  kubernetes lab.internal in-addr.arpa ip6.arpa {\n  }\n}\n"
	for name, cm := range map[string]*corev1.ConfigMap{
		"coredns": coreDNS(coreDNSConfigMap, custom),
		"RKE2's":  coreDNS("rke2-coredns-rke2-coredns", custom),
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, append(objects(), cm)...)
			creds := withCreds()
			d := l.driver(t, &creds)
			d.Active(t.Context())
			synced(t, d)
			m := connect(t, d)
			for range 3 {
				tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"})
				if err != nil || tree.ClusterDomain != "lab.internal" {
					t.Fatalf("the tree's cluster domain is %q, %v; want lab.internal", tree.ClusterDomain, err)
				}
			}
		})
	}

	l := newLab(t, objects()...)
	gets := 0
	var fail error
	l.typed.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		gets++
		if fail != nil {
			return true, nil, fail
		}
		return false, nil, nil
	})
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	now := time.Now()
	d.mu.Lock()
	d.cache.domain.now = func() time.Time { return now }
	d.mu.Unlock()
	tree := func(want string) {
		t.Helper()
		got, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"})
		if err != nil || got.ClusterDomain != want {
			t.Errorf("the tree's cluster domain is %q, %v; want %q", got.ClusterDomain, err, want)
		}
	}
	reads := func(want int) {
		t.Helper()
		l.mu.Lock()
		defer l.mu.Unlock()
		if gets != want {
			t.Errorf("CoreDNS's ConfigMap was read %d times, want %d", gets, want)
		}
	}
	// Without CoreDNS's ConfigMap, the tree has none, and the next read is
	// domainRetry away.
	tree("")
	tree("")
	reads(1)
	if err := l.typed.Tracker().Add(coreDNS(coreDNSConfigMap, k3sCorefile)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(domainRetry)
	tree("cluster.local")
	reads(2)
	// A read that fails keeps the domain, and tries again after
	// domainRetry.
	l.mu.Lock()
	fail = apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, coreDNSConfigMap, errors.New("no"))
	l.mu.Unlock()
	now = now.Add(domainFor - time.Second)
	tree("cluster.local")
	reads(2)
	now = now.Add(time.Second)
	tree("cluster.local")
	reads(3)
	now = now.Add(domainRetry - time.Second)
	tree("cluster.local")
	reads(3)
}
