package hostmapping

import "testing"

func TestDPUNodeClaim(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		wantName    string
		wantPresent bool
	}{
		{name: "no annotations", annotations: nil},
		{name: "unrelated annotation", annotations: map[string]string{"example.com/other": "dpu-node-7"}},
		{
			name:        "present but empty",
			annotations: map[string]string{BMHDPUNodeAnnotation: ""},
			wantPresent: true,
		},
		{
			name:        "present but blank",
			annotations: map[string]string{BMHDPUNodeAnnotation: "   "},
			wantPresent: true,
		},
		{
			name:        "explicit claim",
			annotations: map[string]string{BMHDPUNodeAnnotation: "dpu-node-7"},
			wantName:    "dpu-node-7",
			wantPresent: true,
		},
		{
			name:        "surrounding whitespace is not part of the name",
			annotations: map[string]string{BMHDPUNodeAnnotation: "  dpu-node-7\t"},
			wantName:    "dpu-node-7",
			wantPresent: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			name, present := DPUNodeClaim(test.annotations)
			if name != test.wantName || present != test.wantPresent {
				t.Fatalf("DPUNodeClaim() = %q, %v, want %q, %v", name, present, test.wantName, test.wantPresent)
			}
		})
	}
}
