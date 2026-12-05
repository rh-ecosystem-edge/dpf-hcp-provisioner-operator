package hostreboot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// HostsResponse is the live DPU-to-host snapshot served to the console plugin.
type HostsResponse struct {
	ObservedAt metav1.Time      `json:"observedAt"`
	Clusters   []ClusterHostMap `json:"clusters"`
	// Unattributed holds DPUs with no tenant. It is only populated for callers
	// allowed to list all ManagedClusters.
	Unattributed []HostMapEntry `json:"unattributed,omitempty"`
}

// HostAPIServer serves the mapping from the manager cache. Nothing is stored;
// every response is computed from the informer cache, so it is as fresh as the
// operator's watches.
type HostAPIServer struct {
	resolver   *Reconciler
	restConfig *rest.Config
	addr       string
	certDir    string
	// Authorize returns the cluster names the caller may see and whether the
	// caller's unfiltered LIST succeeded (which is the permission to see
	// unattributed hardware). It defaults to a ManagedCluster list using the
	// caller's token; tests replace it.
	Authorize func(ctx context.Context, token, requested string) (clusters []string, canListAll bool, err error)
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
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/hosts", s.handleHosts)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	server := &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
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

	requested := strings.TrimSpace(r.URL.Query().Get("cluster"))
	authorize := s.Authorize
	if authorize == nil {
		authorize = s.authorize
	}
	names, canListAll, err := authorize(r.Context(), token, requested)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, errHostAPIUnauthorized):
			status = http.StatusUnauthorized
		case errors.Is(err, errHostAPIForbidden):
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// Resolve every DPU once, then partition. A second traversal could see a
	// different Agent binding and duplicate or omit a row.
	entries, err := s.resolver.resolveEntries(ctx)
	if err != nil {
		log.Log.Error(err, "failed to compute host map")
		http.Error(w, "failed to compute host map", http.StatusInternalServerError)
		return
	}
	allowed := make(map[string]struct{}, len(names))
	for _, name := range names {
		allowed[name] = struct{}{}
	}
	byCluster := make(map[string][]HostMapEntry, len(names))
	unattributed := make([]HostMapEntry, 0)
	for _, entry := range entries {
		if entry.Cluster == "" {
			if canListAll {
				unattributed = append(unattributed, entry)
			}
			continue
		}
		if _, ok := allowed[entry.Cluster]; !ok {
			continue
		}
		byCluster[entry.Cluster] = append(byCluster[entry.Cluster], entry)
	}
	clusters := make([]ClusterHostMap, 0, len(names))
	for _, name := range names {
		clusters = append(clusters, ClusterHostMap{
			Cluster:                name,
			MachineAPIVersion:      s.resolver.machineGVK().GroupVersion().String(),
			AgentMachineAPIVersion: s.resolver.agentMachineGVK().GroupVersion().String(),
			DPUs:                   byCluster[name],
		})
	}
	if clusters == nil {
		clusters = []ClusterHostMap{}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	response := HostsResponse{ObservedAt: metav1.Now(), Clusters: clusters}
	if canListAll {
		response.Unattributed = unattributed
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Log.Error(err, "failed to encode host map response")
	}
}

var (
	errHostAPIUnauthorized = errors.New("unauthorized")
	errHostAPIForbidden    = errors.New("forbidden")
)

// authorize lists ManagedClusters with the caller's token. The API server
// filters the list by the user's RBAC, so the returned names are exactly the
// clusters this user may see.
func (s *HostAPIServer) authorize(ctx context.Context, token, requested string) ([]string, bool, error) {
	userClient, err := s.userClient(token)
	if err != nil {
		return nil, false, err
	}
	if requested != "" {
		var mc clusterv1.ManagedCluster
		if err := userClient.Get(ctx, types.NamespacedName{Name: requested}, &mc); err != nil {
			return nil, false, classifyAuthError(err)
		}
		// A named get does not grant the global unattributed view.
		return []string{requested}, false, nil
	}

	var mcs clusterv1.ManagedClusterList
	if err := userClient.List(ctx, &mcs); err != nil {
		return nil, false, classifyAuthError(err)
	}
	names := make([]string, 0, len(mcs.Items))
	for i := range mcs.Items {
		names = append(names, mcs.Items[i].Name)
	}
	// A successful cluster-scoped LIST is the permission to see every cluster;
	// standard RBAC does not filter the list per object. It also authorizes the
	// unattributed hardware view, which has no cluster to scope to.
	return names, true, nil
}

func (s *HostAPIServer) userClient(token string) (client.Client, error) {
	config, err := callerConfig(s.restConfig, token)
	if err != nil {
		return nil, err
	}
	return client.New(config, client.Options{Scheme: s.resolver.Scheme()})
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
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%w: empty bearer token", errHostAPIUnauthorized)
	}
	return &rest.Config{
		Host:        base.Host,
		APIPath:     base.APIPath,
		BearerToken: token,
		UserAgent:   "dpf-hcp-provisioner-operator-host-api",
		Proxy:       base.Proxy,
		TLSClientConfig: rest.TLSClientConfig{
			CAFile:     base.CAFile,
			CAData:     base.CAData,
			ServerName: base.ServerName,
			Insecure:   base.Insecure,
		},
	}, nil
}

func classifyAuthError(err error) error {
	switch {
	case apierrors.IsUnauthorized(err):
		return fmt.Errorf("%w: %v", errHostAPIUnauthorized, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w: %v", errHostAPIForbidden, err)
	default:
		return err
	}
}

func bearerToken(r *http.Request) string {
	const prefix = "bearer "
	header := r.Header.Get("Authorization")
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}
