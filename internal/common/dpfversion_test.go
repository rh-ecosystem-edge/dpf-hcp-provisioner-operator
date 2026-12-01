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

import "testing"

func TestDPFVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		name, version, threshold string
		want                     bool
	}{
		{"older minor", "v26.3.9", "26.11", false},
		{"older GA minor", "v26.4.0", "26.11", false},
		{"older GA patch", "v26.4.999", "26.11", false},
		{"threshold minor", "v26.11.0", "26.11", true},
		{"threshold patch", "v26.11.999", "26.11", true},
		{"numeric minor", "26.11.0", "26.11", true},
		{"development build", "v26.11.0-main.81164ef.hostname-jsonfix.2", "26.11", true},
		{"newer minor", "v26.12.0", "26.11", true},
		{"newer major", "v27.0.0", "26.11", true},
		{"older major", "v25.12.0", "26.11", false},
		{"missing version", "", "26.11", false},
		{"invalid version", "not-a-version", "26.11", false},
		{"missing minor", "v26", "26.11", false},
		{"missing threshold", "v26.11.0", "", false},
		{"invalid threshold", "v26.11.0", "invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DPFVersionAtLeast(tc.version, tc.threshold); got != tc.want {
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
