package hostmapping

import (
	"sort"
	"strings"
	"time"
)

const (
	// BMHHardwareSerialsAnnotation stores the complete serial inventory a host
	// reported, including serials that do not belong to a DPU. It is evidence:
	// matching it against DPUDevices is the mapping controller's job, and this
	// value only records what the host reported. The source is pluggable;
	// today it is the host BMC.
	BMHHardwareSerialsAnnotation = "host.dpu.hcp.io/hardware-serials"

	// BMHHardwareScanAnnotation records when BMHHardwareSerialsAnnotation was
	// taken and a fingerprint of the inputs it was taken with. It lets the
	// resolver skip a scan that would read the same inputs.
	BMHHardwareScanAnnotation = "host.dpu.hcp.io/hardware-serials-scan"
)

const (
	// MaxHardwareSerials bounds the stored inventory. A chassis with real
	// hardware has far fewer serial-bearing devices; the cap keeps broken BMC
	// output from growing the object.
	MaxHardwareSerials = 128

	// MaxHardwareSerialLength bounds one stored serial.
	MaxHardwareSerialLength = 64
)

// ScanRecord is the metadata of one successful inventory read.
type ScanRecord struct {
	// At is when the inventory was read.
	At time.Time
	// Inputs fingerprints the values that shaped the read (BMC address,
	// credentials version, certificate setting and hardware inventory).
	Inputs string
}

// SanitizeHardwareSerials makes BMC-controlled serials safe to store in an
// annotation: printable ASCII without the list delimiters, bounded length and
// count, deduplicated case-insensitively and sorted for a stable value. A
// serial that cannot be stored is dropped, never rewritten: a wrong serial
// could become a wrong match.
func SanitizeHardwareSerials(serials []string) []string {
	byNormalized := make(map[string]string, len(serials))
	for _, raw := range serials {
		serial := strings.TrimSpace(raw)
		if serial == "" || len([]rune(serial)) > MaxHardwareSerialLength || !storableSerial(serial) {
			continue
		}
		normalized := NormalizeSerial(serial)
		if normalized == "" {
			continue
		}
		if _, ok := byNormalized[normalized]; ok {
			continue
		}
		byNormalized[normalized] = serial
	}
	keys := make([]string, 0, len(byNormalized))
	for key := range byNormalized {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > MaxHardwareSerials {
		keys = keys[:MaxHardwareSerials]
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, byNormalized[key])
	}
	return out
}

// storableSerial accepts printable ASCII except the comma and semicolon that
// structure the annotation values.
func storableSerial(serial string) bool {
	for _, r := range serial {
		if r < 0x20 || r > 0x7e || r == ',' || r == ';' {
			return false
		}
	}
	return true
}

// FormatScanRecord renders a scan record in the annotation form
// "v1;at=<RFC3339>;in=<fingerprint>".
func FormatScanRecord(at time.Time, inputs string) string {
	return "v1;at=" + at.UTC().Format(time.RFC3339) + ";in=" + inputs
}

// ParseScanRecord parses FormatScanRecord. A malformed value means "scan
// again".
func ParseScanRecord(raw string) (ScanRecord, bool) {
	parts := strings.Split(raw, ";")
	if len(parts) != 3 || parts[0] != "v1" ||
		!strings.HasPrefix(parts[1], "at=") || !strings.HasPrefix(parts[2], "in=") {
		return ScanRecord{}, false
	}
	at, err := time.Parse(time.RFC3339, strings.TrimPrefix(parts[1], "at="))
	if err != nil {
		return ScanRecord{}, false
	}
	inputs := strings.TrimPrefix(parts[2], "in=")
	if inputs == "" {
		return ScanRecord{}, false
	}
	return ScanRecord{At: at, Inputs: inputs}, true
}
