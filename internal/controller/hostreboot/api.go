package hostreboot

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// HostsResponse is the live DPU-to-host snapshot served to the console plugin.
type HostsResponse struct {
	ObservedAt metav1.Time      `json:"observedAt"`
	Clusters   []ClusterHostMap `json:"clusters"`
	// Unattributed holds DPUs with no tenant. A row appears only when the
	// caller may get the DPU or DPUNode that identifies it.
	Unattributed []HostMapEntry `json:"unattributed,omitempty"`
}

// authorizeFunc decides which tenants and unattributed rows the caller may
// see. The default checks RBAC per object with the caller's own token.
type authorizeFunc func(
	ctx context.Context,
	token string,
	clusters []string,
	unattributed []HostMapEntry,
) (allowed map[string]struct{}, visible []HostMapEntry, err error)

// HostAPIServer serves the mapping from the manager cache. Nothing is stored;
// every response is computed from the informer cache, so it is as fresh as the
// operator's watches.
type HostAPIServer struct {
	resolver   *Reconciler
	restConfig *rest.Config
	addr       string
	certDir    string
	// Authorize overrides the per-object SSAR implementation in tests.
	Authorize authorizeFunc

	ssarOnce  sync.Once
	ssarCache *ssarCache
}

// NewHostAPIServer returns a runnable server. addr "0" disables it.
func NewHostAPIServer(resolver *Reconciler, restConfig *rest.Config, addr, certDir string) *HostAPIServer {
	return &HostAPIServer{
		resolver:   resolver,
		restConfig: restConfig,
		addr:       addr,
		certDir:    certDir,
	}
}

// NeedLeaderElection keeps the server running on every replica.
func (s *HostAPIServer) NeedLeaderElection() bool { return false }

func (s *HostAPIServer) Start(ctx context.Context) error {
	if s.addr == "" || s.addr == "0" {
		return nil
	}
	if s.certDir != "" && !s.certificatePresent() {
		// The chart mounts the service-CA secret as optional so the pod can
		// start before the certificate exists. Wait for it instead of
		// disabling the API until the next restart.
		log.Log.Info("waiting for the host API serving certificate", "dir", s.certDir)
		if !s.waitForCertificate(ctx) {
			return nil
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/hosts", s.handleHosts)
	server := &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// The handler bounds its own work at 20s; leave room to write the reply.
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	errCh := make(chan error, 1)
	if s.certDir != "" {
		server.TLSConfig = &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: s.certificate,
		}
		go func() { errCh <- server.ListenAndServeTLS("", "") }()
	} else {
		// In-cluster HTTP is for local runs; the console proxy requires HTTPS,
		// so production always mounts the serving certificate.
		log.Log.Info("host API serving without TLS; enable the serving certificate for the console proxy", "addr", s.addr)
		go func() { errCh <- server.ListenAndServe() }()
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *HostAPIServer) certificatePresent() bool {
	for _, name := range []string{"tls.crt", "tls.key"} {
		if _, err := os.Stat(filepath.Join(s.certDir, name)); err != nil {
			return false
		}
	}
	return true
}

// certificatePollInterval is a variable so tests can shorten the wait.
var certificatePollInterval = 5 * time.Second

// waitForCertificate blocks until both serving certificate files exist or the
// manager stops. It reports whether the certificate appeared.
func (s *HostAPIServer) waitForCertificate(ctx context.Context) bool {
	ticker := time.NewTicker(certificatePollInterval)
	defer ticker.Stop()
	for {
		if s.certificatePresent() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func (s *HostAPIServer) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	// Reload on every handshake so a rotated service-CA certificate is picked
	// up without a restart.
	cert, err := tls.LoadX509KeyPair(
		filepath.Join(s.certDir, "tls.crt"),
		filepath.Join(s.certDir, "tls.key"),
	)
	if err != nil {
		return nil, err
	}
	return &cert, nil
}

func (s *HostAPIServer) handleHosts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := bearerToken(r)
	if token == "" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	enabled, err := common.HostRebootEnabled(r.Context(), s.resolver.Client)
	if err != nil {
		http.Error(w, "host reboot feature state unavailable", http.StatusInternalServerError)
		return
	}
	if !enabled {
		http.Error(w, "host reboot feature disabled", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// Reject an unauthenticated caller before the map is resolved, so a bogus
	// token cannot make every DPU and Agent be scanned.
	var clientset kubernetes.Interface
	if s.Authorize == nil {
		clientset, err = s.validateToken(ctx, token)
		if err != nil {
			writeAuthError(w, err)
			return
		}
	}
	// Resolve every DPU once, then partition. A second traversal could see a
	// different Agent binding and duplicate or omit a row.
	entries, err := s.resolver.resolveEntries(ctx)
	if err != nil {
		log.Log.Error(err, "failed to compute host map")
		http.Error(w, "failed to compute host map", http.StatusInternalServerError)
		return
	}
	// Candidate tenants come from the operator's cache; the caller's RBAC then
	// decides which of them, and which unattributed hosts, are visible.
	candidates, err := s.resolver.managedClusterNames(ctx)
	if err != nil {
		log.Log.Error(err, "failed to list ManagedClusters")
		http.Error(w, "failed to compute host map", http.StatusInternalServerError)
		return
	}
	byCluster := make(map[string][]HostMapEntry, len(candidates))
	unattributed := make([]HostMapEntry, 0)
	for _, entry := range entries {
		if entry.Cluster == "" {
			unattributed = append(unattributed, entry)
			continue
		}
		byCluster[entry.Cluster] = append(byCluster[entry.Cluster], entry)
	}

	var allowed map[string]struct{}
	var visibleUnattributed []HostMapEntry
	if s.Authorize != nil {
		allowed, visibleUnattributed, err = s.Authorize(ctx, token, candidates, unattributed)
	} else {
		allowed, visibleUnattributed, err = s.authorize(ctx, clientset, token, candidates, unattributed)
	}
	if err != nil {
		writeAuthError(w, err)
		return
	}

	clusters := make([]ClusterHostMap, 0, len(allowed))
	for _, name := range candidates {
		if _, ok := allowed[name]; !ok {
			continue
		}
		clusters = append(clusters, ClusterHostMap{
			Cluster:                name,
			MachineAPIVersion:      s.resolver.machineGVK().GroupVersion().String(),
			AgentMachineAPIVersion: s.resolver.agentMachineGVK().GroupVersion().String(),
			DPUs:                   byCluster[name],
		})
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	response := HostsResponse{
		ObservedAt:   metav1.Now(),
		Clusters:     clusters,
		Unattributed: visibleUnattributed,
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Log.Error(err, "failed to encode host map response")
	}
}

// validateToken rejects an expired or bogus token. The API server
// authenticates before it authorizes, so /version fails with 401 for a token
// that cannot be used, even when there is nothing to authorize.
func (s *HostAPIServer) validateToken(ctx context.Context, token string) (kubernetes.Interface, error) {
	clientset, err := s.userClientset(token)
	if err != nil {
		return nil, err
	}
	if _, err := clientset.Discovery().ServerVersion(); err != nil {
		return nil, err
	}
	return clientset, nil
}

// writeAuthError maps an API error to a response status. Upstream text is
// logged, never echoed: it can contain internal addresses.
func writeAuthError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case apierrors.IsUnauthorized(err):
		status = http.StatusUnauthorized
	case apierrors.IsForbidden(err):
		status = http.StatusForbidden
	case apierrors.IsServiceUnavailable(err), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		status = http.StatusServiceUnavailable
	}
	log.Log.Error(err, "host API authorization failed")
	http.Error(w, http.StatusText(status), status)
}

// authorize checks the caller's RBAC per object with SelfSubjectAccessReview,
// using only the caller's token. A user sees a tenant when they may get the
// ManagedCluster, and an unattributed row when they may get its DPU or
// DPUNode.
func (s *HostAPIServer) authorize(ctx context.Context, clientset kubernetes.Interface, token string, clusters []string, unattributed []HostMapEntry) (map[string]struct{}, []HostMapEntry, error) {
	allowed := make(map[string]struct{}, len(clusters))
	for _, name := range clusters {
		ok, err := s.can(ctx, clientset, token, authzv1.ResourceAttributes{
			Group:    clusterv1.GroupVersion.Group,
			Resource: "managedclusters",
			Verb:     "get",
			Name:     name,
		})
		if err != nil {
			return nil, nil, err
		}
		if ok {
			allowed[name] = struct{}{}
		}
	}

	visible := make([]HostMapEntry, 0, len(unattributed))
	for i := range unattributed {
		attrs, ok := entryAttributes(&unattributed[i])
		if !ok {
			continue
		}
		allowedEntry, err := s.can(ctx, clientset, token, attrs)
		if err != nil {
			return nil, nil, err
		}
		if allowedEntry {
			row := unattributed[i]
			scrubUnattributed(&row)
			visible = append(visible, row)
		}
	}
	return allowed, visible, nil
}

// scrubUnattributed keeps the hardware identity of a row with no tenant but
// removes tenant-scoped refs and any detail text that could name them. The
// caller is authorized for the DPU or DPUNode, not for the tenant it might
// belong to; the DPUNode event carries the full diagnostic for callers who may
// read it.
func scrubUnattributed(entry *HostMapEntry) {
	entry.Agent, entry.AgentMachine, entry.Machine = nil, nil, nil
	entry.Node = ""
	switch entry.Status {
	case StatusAmbiguous, StatusInvalid, StatusAgentMissing:
		entry.Detail = ""
	}
}

// entryAttributes names the object that identifies an unattributed row, so the
// caller's read permission on that object gates the row. Every row has at least
// one of the two; a row with neither is never shown.
func entryAttributes(entry *HostMapEntry) (authzv1.ResourceAttributes, bool) {
	switch {
	case entry.DPU != nil:
		return authzv1.ResourceAttributes{
			Group:     provisioningv1alpha1.GroupVersion.Group,
			Resource:  "dpus",
			Verb:      "get",
			Namespace: entry.DPU.Namespace,
			Name:      entry.DPU.Name,
		}, true
	case entry.DPUNode != nil:
		return authzv1.ResourceAttributes{
			Group:     provisioningv1alpha1.GroupVersion.Group,
			Resource:  "dpunodes",
			Verb:      "get",
			Namespace: entry.DPUNode.Namespace,
			Name:      entry.DPUNode.Name,
		}, true
	default:
		return authzv1.ResourceAttributes{}, false
	}
}

// can answers one SelfSubjectAccessReview, cached briefly per token so a
// console poll does not fan out to the API server on every request.
func (s *HostAPIServer) can(ctx context.Context, clientset kubernetes.Interface, token string, attrs authzv1.ResourceAttributes) (bool, error) {
	now := time.Now()
	key := ssarKey{
		token:     sha256.Sum256([]byte(token)),
		group:     attrs.Group,
		resource:  attrs.Resource,
		namespace: attrs.Namespace,
		name:      attrs.Name,
		verb:      attrs.Verb,
	}
	if allowed, ok := s.ssar().get(key, now); ok {
		return allowed, nil
	}
	review, err := clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
		&authzv1.SelfSubjectAccessReview{
			Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs},
		}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	// An evaluation error is a denial: never grant on an inconclusive review.
	allowed := review.Status.Allowed && review.Status.EvaluationError == ""
	s.ssar().put(key, allowed, now)
	return allowed, nil
}

func (s *HostAPIServer) ssar() *ssarCache {
	s.ssarOnce.Do(func() { s.ssarCache = &ssarCache{} })
	return s.ssarCache
}

// ssarCacheTTL bounds how long a revoked permission can stay visible.
const ssarCacheTTL = 30 * time.Second

// ssarCacheMaxEntries bounds memory when many tokens and objects are queried.
const ssarCacheMaxEntries = 4096

type ssarKey struct {
	token     [sha256.Size]byte
	group     string
	resource  string
	namespace string
	name      string
	verb      string
}

type ssarEntry struct {
	allowed bool
	expires time.Time
}

type ssarCache struct {
	mu      sync.Mutex
	entries map[ssarKey]ssarEntry
}

func (c *ssarCache) get(key ssarKey, now time.Time) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false, false
	}
	if !entry.expires.After(now) {
		delete(c.entries, key)
		return false, false
	}
	return entry.allowed, true
}

func (c *ssarCache) put(key ssarKey, allowed bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[ssarKey]ssarEntry)
	}
	if len(c.entries) >= ssarCacheMaxEntries {
		for k, entry := range c.entries {
			if !entry.expires.After(now) {
				delete(c.entries, k)
			}
		}
		// Still full: evict arbitrary entries down to half the cap rather than
		// wiping the map, which would send every subsequent request to the API.
		for k := range c.entries {
			if len(c.entries) < ssarCacheMaxEntries/2 {
				break
			}
			delete(c.entries, k)
		}
	}
	c.entries[key] = ssarEntry{allowed: allowed, expires: now.Add(ssarCacheTTL)}
}

func (s *HostAPIServer) userClientset(token string) (kubernetes.Interface, error) {
	config, err := callerConfig(s.restConfig, token)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(config)
}

// callerConfig builds a client config that carries only the caller's identity:
// the API host and CA trust from the manager config, the caller's bearer token,
// and a generic User-Agent. Client certificates, impersonation, basic auth,
// exec/auth providers and transport wrappers are dropped so the request can
// never act as the operator or as some other user.
func callerConfig(base *rest.Config, token string) (*rest.Config, error) {
	if base == nil {
		return nil, fmt.Errorf("host API has no REST config")
	}
	return &rest.Config{
		Host:        base.Host,
		APIPath:     base.APIPath,
		BearerToken: token,
		UserAgent:   "dpf-hcp-provisioner-operator-host-api",
		Proxy:       base.Proxy,
		// Bound every review and token probe even when the caller's context
		// has no deadline.
		Timeout: 10 * time.Second,
		// JSON does not depend on the target API server supporting protobuf
		// for the objects we review.
		ContentConfig: rest.ContentConfig{
			ContentType:        "application/json",
			AcceptContentTypes: "application/json",
		},
		TLSClientConfig: rest.TLSClientConfig{
			CAFile:     base.CAFile,
			CAData:     base.CAData,
			ServerName: base.ServerName,
			Insecure:   base.Insecure,
		},
	}, nil
}

func bearerToken(r *http.Request) string {
	const prefix = "bearer "
	header := r.Header.Get("Authorization")
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}
