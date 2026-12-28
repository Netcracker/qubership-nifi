package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

const benchmarkArchiveRoot = "flows"
const benchmarkArchiveLimit = 25 << 20

func BenchmarkBatchPreflight(b *testing.B) {
	for _, count := range []int{10, 100, 500, 1000} {
		for _, topology := range []string{"independent", "chain", "shared", "cycle"} {
			b.Run(fmt.Sprintf("%d/%s", count, topology), func(b *testing.B) {
				benchmarkBatchPreflight(b, count, 40, topology)
			})
		}
	}
	b.Run("500/large-shared", func(b *testing.B) {
		benchmarkBatchPreflight(b, 500, 160, "shared")
	})
}

func benchmarkBatchPreflight(b *testing.B, count, processorCount int, topology string) {
	entries, jsonBytes, edgeCount := benchmarkBatchEntries(b, count, processorCount, topology)
	archive := makeBatchZIP(b, entries...)
	ctx := b.Context()
	flows, err := readBatchArchive(ctx, archive, benchmarkArchiveRoot, benchmarkArchiveLimit, entity.DefaultBatchFlowSize)
	if err != nil || len(flows) != count {
		b.Fatalf("readBatchArchive() = %d flows, %v; want %d flows, nil", len(flows), err, count)
	}
	verifyBenchmarkOrder(b, flows, edgeCount, topology == "cycle")
	if topology != "cycle" {
		b.Run("readZIP", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				got, err := readBatchArchive(ctx, archive, benchmarkArchiveRoot, benchmarkArchiveLimit, entity.DefaultBatchFlowSize)
				if err != nil || len(got) != count {
					b.Fatalf("readBatchArchive() = %d flows, %v; want %d flows, nil", len(got), err, count)
				}
			}
			b.ReportMetric(float64(len(archive)), "zip_B")
			b.ReportMetric(float64(jsonBytes), "json_B")
			b.ReportMetric(float64(edgeCount), "edges")
		})
		b.Run("graph", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ordered, err := orderBatchFlows(ctx, flows)
				if err != nil || len(ordered) != count {
					b.Fatalf("orderBatchFlows() = %d flows, %v; want %d flows, nil", len(ordered), err, count)
				}
			}
			b.ReportMetric(float64(edgeCount), "edges")
		})
	} else {
		b.Run("graph", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ordered, err := orderBatchFlows(ctx, flows)
				if ordered != nil || !errors.Is(err, entity.ErrInvalidFlowDependencies) {
					b.Fatalf("orderBatchFlows() = %v, %v; want nil, ErrInvalidFlowDependencies", ordered, err)
				}
			}
			b.ReportMetric(float64(edgeCount), "edges")
		})
	}
}

func benchmarkBatchEntries(b *testing.B, count, processorCount int, topology string) ([]batchZIPEntry, int, int) {
	b.Helper()
	processors := make([]map[string]any, processorCount)
	for i := range processors {
		processors[i] = map[string]any{
			"identifier": fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
			"name":       fmt.Sprintf("Update attributes %d", i),
			"type":       "org.apache.nifi.processors.attributes.UpdateAttribute",
			"bundle":     map[string]string{"group": "org.apache.nifi", "artifact": "nifi-update-attribute-nar", "version": "2.0.0"},
			"properties": map[string]string{
				"source": "${filename}", "routing.key": fmt.Sprintf("orders.%03d", i),
				"target.path": fmt.Sprintf("/data/orders/partition-%03d/${filename}", i),
			},
			"schedulingPeriod": "0 sec", "schedulingStrategy": "TIMER_DRIVEN", "concurrentlySchedulableTaskCount": 1,
			"position": map[string]int{"x": i * 120, "y": i * 80},
		}
	}
	entries := make([]batchZIPEntry, 0, count)
	var jsonBytes, edgeCount int
	for i := count - 1; i >= 0; i-- {
		var children []int
		switch topology {
		case "chain", "cycle":
			if i < count-1 {
				children = []int{i + 1}
			} else if topology == "cycle" {
				children = []int{0}
			}
		case "shared":
			if i >= 5 {
				children = []int{0, 1, 2, 3, 4}
			}
		}
		groups := make([]map[string]any, 0, len(children))
		for _, child := range children {
			groups = append(groups, map[string]any{
				"versionedFlowCoordinates": map[string]string{
					"bucketId": "bucket", "flowId": fmt.Sprintf("flow-%04d", child),
					"branch": "main", "version": "1111111111111111111111111111111111111111",
				},
			})
		}
		name := fmt.Sprintf("flow-%04d", i)
		data, err := json.Marshal(map[string]any{
			"snapshotMetadata": map[string]string{"flowIdentifier": name},
			"flowContents":     map[string]any{"name": name, "processors": processors, "processGroups": groups},
		})
		if err != nil {
			b.Fatal(err)
		}
		entries = append(entries, batchZIPEntry{name: benchmarkArchiveRoot + "/bucket/" + name + ".json", content: string(data)})
		jsonBytes += len(data)
		edgeCount += len(children)
	}
	return entries, jsonBytes, edgeCount
}

func verifyBenchmarkOrder(b *testing.B, flows []batchFlow, expectedEdges int, cyclic bool) {
	b.Helper()
	edges := 0
	for _, flow := range flows {
		edges += len(flow.childPaths)
	}
	if edges != expectedEdges {
		b.Fatalf("discovered dependencies = %d, want %d", edges, expectedEdges)
	}
	ordered, err := orderBatchFlows(b.Context(), flows)
	if cyclic {
		if ordered != nil || !errors.Is(err, entity.ErrInvalidFlowDependencies) {
			b.Fatalf("orderBatchFlows() = %v, %v; want nil, ErrInvalidFlowDependencies", ordered, err)
		}
		return
	}
	if err != nil || len(ordered) != len(flows) {
		b.Fatalf("orderBatchFlows() = %d flows, %v; want %d flows, nil", len(ordered), err, len(flows))
	}
	seen := make(map[string]bool, len(ordered))
	for _, flow := range ordered {
		for _, child := range flow.childPaths {
			if !seen[child] {
				b.Fatalf("dependency %q appears after parent %q", child, flow.path)
			}
		}
		seen[flow.path] = true
	}
}
