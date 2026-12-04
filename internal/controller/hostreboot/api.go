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
}

// HostAPIServer serves the mapping from the manager cache. Nothing is stored;
// every response is computed from the informer cache, so it is as fresh as the
// operator's watches.
type HostAPIServer struct {
	resolver   *Reconciler
	restConfig *rest.Config
	addr       string
	certDir    string
	// Authorize returns the cluster names the caller may see. It defaults to a
	// ManagedCluster list using the caller's token; tests replace it.
	Authorize func(ctx context.Context, token, requested string) ([]string, error)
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
	names, err := authorize(r.Context(), token, requested)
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
	clusters := make([]ClusterHostMap, 0, len(names))
	for _, name := range names {
		hostMap, err := s.resolver.buildHostMap(ctx, name)
		if err != nil {
			log.Log.Error(err, "failed to compute host map", "cluster", name)
			http.Error(w, "failed to compute host map", http.StatusInternalServerError)
			return
		}
		clusters = append(clusters, hostMap)
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(HostsResponse{ObservedAt: metav1.Now(), Clusters: clusters}); err != nil {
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
func (s *HostAPIServer) authorize(ctx context.Context, token, requested string) ([]string, error) {
	userClient, err := s.userClient(token)
	if err != nil {
		return nil, err
	}
	if requested != "" {
		var mc clusterv1.ManagedCluster
		if err := userClient.Get(ctx, types.NamespacedName{Name: requested}, &mc); err != nil {
			return nil, classifyAuthError(err)
		}
		return []string{requested}, nil
	}

	var mcs clusterv1.ManagedClusterList
	if err := userClient.List(ctx, &mcs); err != nil {
		return nil, classifyAuthError(err)
	}
	names := make([]string, 0, len(mcs.Items))
	for i := range mcs.Items {
		names = append(names, mcs.Items[i].Name)
	}
	return names, nil
}

func (s *HostAPIServer) userClient(token string) (client.Client, error) {
	if s.restConfig == nil {
		return nil, fmt.Errorf("host API has no REST config")
	}
	config := rest.CopyConfig(s.restConfig)
	config.BearerToken = token
	config.BearerTokenFile = ""
	config.Username = ""
	config.Password = ""
	return client.New(config, client.Options{Scheme: s.resolver.Scheme()})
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
