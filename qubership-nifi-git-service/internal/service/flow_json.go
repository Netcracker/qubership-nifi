package service

import (
	"bytes"
	"encoding/json"
	"maps"
	"path"
	"reflect"
	"strconv"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

// flowMatches compares snapshots after ignoring snapshot metadata and normalizing the flow identifier.
func flowMatches(content []byte, desired map[string]any, destinationPath string) bool {
	stored, err := entity.DecodeFlow(content)
	if err != nil {
		return false
	}
	flowID := destinationFlowID(destinationPath)
	return equalJSON(flowForComparison(stored, flowID), flowForComparison(desired, flowID))
}

func flowForComparison(flow map[string]any, flowID string) map[string]any {
	comparable := maps.Clone(flow)
	delete(comparable, "snapshotMetadata")
	normalizeFlowIdentifier(comparable, flowID)
	return comparable
}

func destinationFlowID(destinationPath string) string {
	return strings.TrimSuffix(path.Base(destinationPath), ".json")
}

// normalizeFlowIdentifier sets the registered flow identifier from the destination.
func normalizeFlowIdentifier(flow map[string]any, flowID string) {
	details, ok := flow["flow"].(map[string]any)
	if !ok {
		return
	}
	if _, present := details["identifier"]; present {
		details = maps.Clone(details)
		details["identifier"] = flowID
		flow["flow"] = details
	}
}

// prepareFlowForWrite normalizes snapshot metadata and returns the Git commit message.
func prepareFlowForWrite(flow map[string]any, destinationPath string) string {
	flowID := destinationFlowID(destinationPath)
	normalizeFlowIdentifier(flow, flowID)

	metadata, ok := flow["snapshotMetadata"].(map[string]any)
	if !ok || metadata == nil {
		metadata = make(map[string]any)
		flow["snapshotMetadata"] = metadata
	}
	comments, _ := metadata["comments"].(string)
	metadata["flowIdentifier"] = flowID
	for _, field := range []string{"bucketIdentifier", "branch", "version", "comments"} {
		delete(metadata, field)
	}
	if strings.TrimSpace(comments) != "" {
		return comments
	}
	return "Import NiFi flow " + destinationPath
}

func equalJSON(left, right any) bool {
	switch value := left.(type) {
	case map[string]any:
		other, ok := right.(map[string]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for key, item := range value {
			otherItem, ok := other[key]
			if !ok || !equalJSON(item, otherItem) {
				return false
			}
		}
		return true
	case []any:
		other, ok := right.([]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for i, item := range value {
			if !equalJSON(item, other[i]) {
				return false
			}
		}
		return true
	case json.Number:
		other, ok := right.(json.Number)
		if !ok {
			return false
		}
		if value == other {
			return true
		}
		leftDigits, leftExponent := decimalParts(string(value))
		rightDigits, rightExponent := decimalParts(string(other))
		return leftDigits == rightDigits && leftExponent == rightExponent
	default:
		return reflect.DeepEqual(left, right)
	}
}

// decimalParts returns the signed significant digits and decimal exponent without rounding.
func decimalParts(number string) (string, string) {
	exponent := "0"
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		exponent = number[i+1:]
		number = number[:i]
	}
	negative := strings.HasPrefix(number, "-")
	number = strings.TrimPrefix(number, "-")
	shift := 0
	if i := strings.IndexByte(number, '.'); i >= 0 {
		shift -= len(number) - i - 1
		number = number[:i] + number[i+1:]
	}
	number = strings.TrimLeft(number, "0")
	if number == "" {
		return "0", "0"
	}
	digits := strings.TrimRight(number, "0")
	shift += len(number) - len(digits)
	if negative {
		digits = "-" + digits
	}
	return digits, adjustedExponent(exponent, shift)
}

// adjustedExponent adds a digit-count offset to an exponent in linear time,
// even when a JSON number's exponent exceeds the range of a machine integer.
func adjustedExponent(exponent string, shift int) string {
	negative := strings.HasPrefix(exponent, "-")
	digits := strings.TrimLeft(strings.TrimLeft(exponent, "+-"), "0")
	if len(digits) <= 18 {
		value, _ := strconv.ParseInt(digits, 10, 64)
		if negative {
			value = -value
		}
		return strconv.FormatInt(value+int64(shift), 10)
	}

	const base = int64(1_000_000_000_000_000_000)
	split := len(digits) - 18
	prefix := digits[:split]
	tail, _ := strconv.ParseInt(digits[split:], 10, 64)
	if negative {
		shift = -shift
	}
	tail += int64(shift)
	switch {
	case tail >= base:
		prefix = adjustPrefix(prefix, 1)
		tail -= base
	case tail < 0:
		prefix = adjustPrefix(prefix, -1)
		tail += base
	}
	suffix := strconv.FormatInt(tail, 10)
	result := strings.TrimLeft(prefix+strings.Repeat("0", 18-len(suffix))+suffix, "0")
	if negative {
		return "-" + result
	}
	return result
}

// adjustPrefix carries or borrows one from a nonzero decimal integer.
func adjustPrefix(prefix string, adjustment int) string {
	digits := []byte(prefix)
	for i := len(digits) - 1; i >= 0; i-- {
		digit := int(digits[i]-'0') + adjustment
		if digit >= 0 && digit <= 9 {
			digits[i] = byte(digit) + '0'
			return string(digits)
		}
		if digit == 10 {
			digits[i] = '0'
		} else {
			digits[i] = '9'
		}
	}
	return "1" + string(digits)
}

func encodeFlow(flow map[string]any) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(flow); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}
