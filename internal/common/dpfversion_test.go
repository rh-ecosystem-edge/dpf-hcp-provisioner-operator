/*
Copyright 2025.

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

package common

import (
	"testing"

	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/dpfdefaults"
)

func TestDPFVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		name, version, threshold string
		want                     bool
		wantErr                  bool
	}{
		{"older minor", "v29.12.0", "30.0", false, false},
		{"older patch", "v29.12.999", "30.0", false, false},
		{"threshold minor", "v30.0.0", "30.0", true, false},
		{"threshold patch", "v30.0.999", "30.0", true, false},
		{"numeric minor", "30.0.0", "30.0", true, false},
		{"development build", "v30.0.0-main.81164ef.hostname-jsonfix.2", "30.0", true, false},
		{"newer minor", "v30.1.0", "30.0", true, false},
		{"newer major", "v31.0.0", "30.0", true, false},
		{"older major", "v29.12.0", "30.0", false, false},
		{"missing version", "", "30.0", false, true},
		{"invalid version", "not-a-version", "30.0", false, true},
		{"major only below threshold", "v29", "30.0", false, false},
		{"major only at threshold", "v30", "30.0", true, false},
		{"missing threshold", "v30.0.0", "", false, true},
		{"invalid threshold", "v30.0.0", "invalid", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DPFVersionAtLeast(tc.version, tc.threshold)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DPFVersionAtLeast(%q, %q) = %t, want error", tc.version, tc.threshold, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("DPFVersionAtLeast(%q, %q) unexpected error: %v", tc.version, tc.threshold, err)
			}
			if got != tc.want {
				t.Fatalf("DPFVersionAtLeast(%q, %q) = %t, want %t", tc.version, tc.threshold, got, tc.want)
			}
		})
	}
}

func TestDPFMajorMinorFromVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
		wantErr bool
	}{
		{
			name:    "strips v prefix and patch",
			version: "v26.4.1",
			want:    "26.4",
		},
		{
			name:    "no v prefix",
			version: "26.4.0",
			want:    "26.4",
		},
		{
			name:    "strips git suffix",
			version: "26.4.0-f314aa17",
			want:    "26.4",
		},
		{
			name:    "prerelease suffix",
			version: "v26.4.0-rc.1",
			want:    "26.4",
		},
		{
			name:    "major only",
			version: "v26",
			wantErr: true,
		},
		{
			name:    "empty",
			version: "",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DPFMajorMinorFromVersion(tt.version)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMinimumSupportedDPFVersionHasDefaultsRow(t *testing.T) {
	dedicated := dpfdefaults.SupportedDPFVersions()
	for _, v := range dedicated {
		if v == MinimumSupportedDPFVersion {
			return
		}
	}
	t.Fatalf("MinimumSupportedDPFVersion %q has no dedicated row in dpfversions.json (dedicated rows: %v); add a row or update the constant",
		MinimumSupportedDPFVersion, dedicated)
}
