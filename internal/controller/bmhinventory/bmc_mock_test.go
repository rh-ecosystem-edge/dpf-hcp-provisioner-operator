package bmhinventory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fixtureDir is resolved from the package directory, which is the working
// directory `go test` uses.
const fixtureDir = "../../../test/redfish-fixtures"

// fixtureBundle is one generated profile: the BMC responses the scanner may
// request, projected to the fields it reads. See hack/redfish-fixtures.
type fixtureBundle struct {
	Source struct {
		Repo    string `json:"repo"`
		Commit  string `json:"commit"`
		Profile string `json:"profile"`
	} `json:"source"`
	Resources map[string]struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"resources"`
}

func loadFixture(t *testing.T, profile string) *fixtureBundle {
	t.Helper()
	path := filepath.Join(fixtureDir, profile+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fixture %s: %v", path, err)
	}
	var bundle fixtureBundle
	if err := json.Unmarshal(data, &bundle); err != nil {
		t.Fatalf("fixture %s: %v", path, err)
	}
	return &bundle
}

// fixtureHandler replays a bundle. A path the bundle does not record is a
// 404, exactly as the BMC answered during the crawl.
func fixtureHandler(t *testing.T, profile string) http.Handler {
	t.Helper()
	bundle := loadFixture(t, profile)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resource, ok := bundle.Resources[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resource.Status)
		_, _ = w.Write(resource.Body)
	})
}

// The expected sets are the exact serials each profile exposes, trimmed and
// sorted. They are hand-reviewed: a regenerated bundle must be matched by a
// matching edit here, so an upstream change cannot silently rewrite what the
// test claims to cover.
func TestBMCMockFixtures(t *testing.T) {
	tests := []struct {
		profile string
		want    []string
	}{
		{
			profile: "dell_poweredge_r750",
			want:    []string{"020000000004", "MT020000000003"},
		},
		{
			profile: "dell_poweredge_r760_bf4",
			want:    []string{"020000000004", "MT020000000003"},
		},
		{
			profile: "generic_ami",
			want:    []string{"MT020000000003"},
		},
		{
			profile: "generic_supermicro",
			want:    []string{"MT020000000003"},
		},
		{
			profile: "hpe_proliant_dl380a_gen11",
			want:    []string{"020000000004", "MT020000000003"},
		},
		{
			profile: "lenovo_gb300_nvl",
			want: []string{
				"020000000004",
				"0x000000017FFFFFFFFF00000000000001",
				"0x000000017FFFFFFFFF00000000000002",
				"165300000001",
				"165300000002",
				"1821220000000",
				"MT020000000003",
				"MT2524000001",
				"MT2524000002",
			},
		},
		{
			profile: "nvidia_dgx_gb300",
			want: []string{
				"020000000004",
				"0x000000017831E0C9100000000F018200",
				"0x000000017831E0C91000000018018240",
				"1642225000086",
				"1642225000100",
				"1821220000000",
				"MT020000000003",
				"MT2521XZ0GJM",
				"MT2521XZ0GJM-SYNTH",
			},
		},
		{
			profile: "nvidia_dgx_h100",
			want: []string{
				"020000000004",
				"06000000010D",
				"1652900000001",
				"1652900000002",
				"1652900000003",
				"1652900000004",
				"1652900000005",
				"1652900000006",
				"1652900000007",
				"1652900000008",
				"1663223000002",
				"MT020000000003",
				"MT060000000101",
				"MT2307X00001",
				"MT2307X00002",
			},
		},
		{
			profile: "supermicro_gb300_nvl",
			want: []string{
				"020000000004",
				"0x00000001784191C11000000008018040",
				"0x000000017844A04120000000120081C0",
				"1764625800673",
				"1764625801410",
				"1821220000000",
				"MT020000000003",
				"MT2609603LCN",
				"MT2609603LQ2",
			},
		},
		{
			profile: "wiwynn_gb200_nvl",
			want: []string{
				"0x000000017FFFFFFFFF00000000000001",
				"0x000000017FFFFFFFFF00000000000002",
				"165300000001",
				"165300000002",
				"1821220000000",
				"MT0000000001",
				"MT0000000002",
				"MT020000000003",
				"MT020000000006",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.profile, func(t *testing.T) {
			server := httptest.NewTLSServer(fixtureHandler(t, test.profile))
			t.Cleanup(server.Close)

			got, err := NewHTTPRedfishClient().SerialNumbers(
				context.Background(), server.URL, Credentials{Username: "root", Password: "calvin"}, true)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("serials = %v, want %v", got, test.want)
			}
		})
	}
}
