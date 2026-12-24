package kubernetes

import (
	"context"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	k8s "k8s.io/client-go/kubernetes"
)

// Where CoreDNS keeps its configuration, the Corefile, whose kubernetes
// plugin names the cluster's DNS domain (#223): the ConfigMap coredns in
// kube-system, as kubeadm, k3s and most distributions name it; another's
// of kube-system with a Corefile, such as RKE2's
// rke2-coredns-rke2-coredns, without it.
const (
	coreDNSNamespace = "kube-system"
	coreDNSConfigMap = "coredns"
	corefileKey      = "Corefile"
)

// domainFor is how long the cluster's DNS domain is kept once read, and
// domainRetry how soon it's read again while it can't be: CoreDNS's
// configuration seldom changes.
const (
	domainFor   = 5 * time.Minute
	domainRetry = 30 * time.Second
)

// domainCache keeps the cluster's DNS domain, which every tree carries, so
// that the trees that a page asks for at once read it once.
type domainCache struct {
	mu     sync.Mutex
	domain string
	// next is when it's read again.
	next time.Time
	now  func() time.Time
}

// get returns the cluster's DNS domain, such as cluster.local, read again
// once its time has passed, or "" while it can't be read. A read that
// fails keeps what the last one read.
func (c *domainCache) get(ctx context.Context, cs k8s.Interface) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if t := now(); t.Before(c.next) {
		return c.domain
	}
	domain, err := readClusterDomain(ctx, cs)
	if err == nil && domain != "" {
		c.domain, c.next = domain, now().Add(domainFor)
	} else {
		c.next = now().Add(domainRetry)
	}
	return c.domain
}

// readClusterDomain reads the cluster's DNS domain from CoreDNS's
// Corefile, within readyTimeout: "" when CoreDNS's configuration names
// none, as where the cluster runs kube-dns instead.
func readClusterDomain(ctx context.Context, cs k8s.Interface) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	cms := cs.CoreV1().ConfigMaps(coreDNSNamespace)
	cm, err := cms.Get(ctx, coreDNSConfigMap, metav1.GetOptions{})
	switch {
	case err == nil:
		if domain := corefileDomain(cm.Data[corefileKey]); domain != "" {
			return domain, nil
		}
	case !apierrors.IsNotFound(err):
		return "", err
	}
	list, err := cms.List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
	}
	for _, cm := range list.Items {
		if domain := corefileDomain(cm.Data[corefileKey]); domain != "" {
			return domain, nil
		}
	}
	return "", nil
}

// corefileDomain returns the cluster's DNS domain in a Corefile: the first
// zone of its kubernetes plugin that isn't a reverse one, such as
// cluster.local in "kubernetes cluster.local in-addr.arpa ip6.arpa {", in
// lower case, without a trailing dot; "" without one.
func corefileDomain(corefile string) string {
	for line := range strings.Lines(corefile) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "kubernetes" {
			continue
		}
		for _, zone := range fields[1:] {
			if strings.HasPrefix(zone, "{") || strings.HasPrefix(zone, "#") {
				break
			}
			zone = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(zone, "{"), "."))
			if zone == "" || zone == "in-addr.arpa" || zone == "ip6.arpa" || strings.HasSuffix(zone, ".in-addr.arpa") ||
				strings.HasSuffix(zone, ".ip6.arpa") {
				continue
			}
			if len(validation.IsDNS1123Subdomain(zone)) == 0 {
				return zone
			}
		}
	}
	return ""
}
