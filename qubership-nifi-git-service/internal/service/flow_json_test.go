package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestFlowMatchesRejectsAddedContent(t *testing.T) {
	const stored = `{"flowContents":{"processors":[{"name":"first","properties":{"Log Level":"info"}}]}}`
	tests := []struct {
		name    string
		desired string
	}{
		{"appended processor", `{"flowContents":{"processors":[{"name":"first","properties":{"Log Level":"info"}},{"name":"second"}]}}`},
		{"added property", `{"flowContents":{"processors":[{"name":"first","properties":{"Log Level":"info","Batch Size":"10"}}]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desired, err := entity.DecodeFlow([]byte(tt.desired))
			if err != nil {
				t.Fatalf("DecodeFlow(%s) = %v, want valid flow JSON", tt.desired, err)
			}
			if got := flowMatches([]byte(stored), desired, "nifi/versioned-flows/orders/parent.json"); got {
				t.Errorf("flowMatches(%s, %s) = %t, want false", stored, tt.desired, got)
			}
		})
	}
}

func TestJSONNumberEquality(t *testing.T) {
	tests := []struct {
		name  string
		left  string
		right string
		want  bool
	}{
		{"signed zero", "-0.00e999", "0", true},
		{"decimal and exponent", "1.20", "12e-1", true},
		{"integer precision", "9007199254740993", "9007199254740992", false},
		{"large exponent carry", "1e100000000000000000000", "10e99999999999999999999", true},
		{"large exponent borrow", "1e100000000000000000000", "0.1e100000000000000000001", true},
		{"large negative exponent", "1e-100000000000000000000", "0.1e-99999999999999999999", true},
		{"large distinct exponent", "1e100000000000000000000", "10e100000000000000000000", false},
		{"negative coefficients", "-1.2e100000000000000000000", "-12e99999999999999999999", true},
		{"very long exponent", "1e1" + strings.Repeat("0", 100_000), "10e" + strings.Repeat("9", 100_000), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := equalJSON(json.Number(tt.left), json.Number(tt.right))
			if got != tt.want {
				t.Errorf("equalJSON(%s, %s) = %t, want %t", abbreviateNumber(tt.left), abbreviateNumber(tt.right), got, tt.want)
			}
		})
	}
}

func abbreviateNumber(value string) string {
	if len(value) <= 100 {
		return value
	}
	return value[:40] + "..." + value[len(value)-40:]
}
