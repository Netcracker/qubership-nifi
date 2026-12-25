package controller

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/gitprovider"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
)

const benchmarkFlowCount = 500
const benchmarkBatchLimit = 25 << 20

type benchmarkFlow struct {
	bucket  string
	name    string
	path    string
	content string
}

func BenchmarkBatchImport500(b *testing.B) {
	flows, archive, jsonBytes := batchBenchmarkData(b)
	body, contentType := batchMultipart(b, batchParts(archive)...)
	for _, fixture := range importFixtures {
		for _, scenario := range []struct {
			name    string
			creates bool
			updates int
		}{
			{name: "create", creates: true},
			{name: "unchanged"},
			{name: "update250", updates: 250},
		} {
			b.Run(fixture.provider+"/"+scenario.name, func(b *testing.B) {
				steps, want := batchBenchmarkSteps(fixture, flows, scenario.creates, scenario.updates)
				archiveSize := float64(len(archive))
				benchmarkBatchHTTP(b, fixture, steps, want, body, contentType)
				b.ReportMetric(archiveSize, "zip_B")
				b.ReportMetric(float64(jsonBytes), "json_B")
			})
		}
	}
}

func batchBenchmarkData(b *testing.B) ([]benchmarkFlow, []byte, int) {
	b.Helper()
	processors := make([]map[string]any, 40)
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
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	flows := make([]benchmarkFlow, 0, benchmarkFlowCount)
	var jsonBytes int
	for i := range benchmarkFlowCount {
		bucket := fmt.Sprintf("bucket-%02d", i/10)
		name := fmt.Sprintf("flow-%04d", i)
		content := jsonText(map[string]any{
			"snapshotMetadata": map[string]string{"flowIdentifier": name},
			"flowContents":     map[string]any{"name": name, "processors": processors, "processGroups": []any{}},
		})
		file, err := writer.Create(testArchiveRoot + "/" + bucket + "/" + name + ".json")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.WriteString(file, content); err != nil {
			b.Fatal(err)
		}
		flows = append(flows, benchmarkFlow{bucket: bucket, name: name, path: "nifi/versioned-flows/" + bucket + "/" + name + ".json", content: content})
		jsonBytes += len(content)
	}
	if err := writer.Close(); err != nil {
		b.Fatal(err)
	}
	return flows, data.Bytes(), jsonBytes
}

type benchmarkStoredFlow struct {
	content string
	commit  string
	blob    string
}

func batchBenchmarkSteps(f importFixture, flows []benchmarkFlow, creates bool, updates int) ([]importStep, entity.BatchImportResponse) {
	directories := make(map[string]map[string]benchmarkStoredFlow)
	for i, flow := range flows {
		if directories[flow.bucket] == nil {
			directories[flow.bucket] = map[string]benchmarkStoredFlow{"README.txt": {blob: importBlob}}
		}
		if !creates {
			content := flow.content
			if i < updates {
				content = strings.Replace(content, `"name":"`+flow.name+`"`, `"name":"previous-`+flow.name+`"`, 1)
			}
			directories[flow.bucket][flow.name+".json"] = benchmarkStoredFlow{content: content, commit: fmt.Sprintf("%040x", i+1), blob: testBlobSHA(content)}
		}
	}
	steps := f.begin()
	head := importHead
	want := entity.BatchImportResponse{Provider: f.provider, Repository: f.repository, BranchName: importTarget, Status: entity.BatchStatusSucceeded, Results: make([]entity.BatchFlowResult, 0, len(flows))}
	for i, flow := range flows {
		if i > 0 {
			steps = append(steps, f.head(head))
		}
		directory := directories[flow.bucket]
		name := flow.name + ".json"
		previous, exists := directory[name]
		kind := ""
		if exists {
			kind = "blob"
		}
		reads := f.read(f.repository, head, flow.bucket, flow.name, previous.content, previous.commit, kind)
		reads[1].body = benchmarkDirectoryResponse(f.provider, flow.bucket, directory)
		steps = append(steps, reads...)
		if !creates && i >= updates {
			steps = append(steps, f.fileVersion(head, flow.bucket, flow.name, previous.commit)...)
			steps = append(steps, f.head(head))
			want.Results = append(want.Results, entity.BatchFlowResult{Path: flow.path, Status: entity.BatchFlowStatusUnchanged, CommitSHA: previous.commit})
			continue
		}
		commit := fmt.Sprintf("%040x", len(flows)+i+1)
		write := f.writeExpected(flow.content, "Import NiFi flow "+flow.path, exists, http.StatusCreated)
		write.writePath = flow.path
		write.body = f.commitResponse(flow.content, commit, head)
		write.previousBlob, write.previousCommit = previous.blob, previous.commit
		if f.provider == "github" {
			write.path = f.base(f.repository) + "/contents/" + flow.path
			if exists {
				write.status = http.StatusOK
			}
		}
		steps = append(steps, f.head(head), write, f.head(commit))
		directory[name] = benchmarkStoredFlow{content: flow.content, commit: commit, blob: testBlobSHA(flow.content)}
		head = commit
		want.Results = append(want.Results, entity.BatchFlowResult{Path: flow.path, Status: entity.BatchFlowStatusCommitted, CommitSHA: commit})
	}
	return steps, want
}

func benchmarkDirectoryResponse(provider, bucket string, directory map[string]benchmarkStoredFlow) string {
	names := make([]string, 0, len(directory))
	for name := range directory {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]map[string]string, 0, len(names))
	for _, name := range names {
		path := "nifi/versioned-flows/" + bucket + "/" + name
		blob := directory[name].blob
		if provider == "github" {
			entries = append(entries, map[string]string{"path": path, "type": "file", "sha": blob})
		} else {
			entries = append(entries, map[string]string{"path": path, "name": name, "type": "blob", "mode": "100644", "id": blob})
		}
	}
	if provider == "github" {
		return jsonText(map[string]any{"type": "dir", "entries": entries})
	}
	return jsonText(entries)
}

func benchmarkBatchHTTP(b *testing.B, f importFixture, steps []importStep, want entity.BatchImportResponse, body []byte, contentType string) {
	b.Helper()
	expectedContent := make([]string, len(steps))
	var expectedWrites int
	for i, step := range steps {
		if step.writeJSON != "" {
			expectedContent[i] = base64.StdEncoding.EncodeToString([]byte(step.writeJSON))
			expectedWrites++
		}
	}
	var calls, writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) {
			b.Errorf("unexpected Git call %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		step := steps[i]
		if r.Method != step.method || r.URL.EscapedPath() != step.path || r.URL.Query().Encode() != step.query.Encode() || r.Header.Get("Authorization") != "Bearer git-token" {
			b.Errorf("Git call %d = %s %s, want %s %s?%s with Git token", i, r.Method, r.URL.RequestURI(), step.method, step.path, step.query.Encode())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if step.accept != "" && r.Header.Get("Accept") != step.accept {
			b.Errorf("Git Accept = %q, want %q", r.Header.Get("Accept"), step.accept)
		}
		if expectedContent[i] != "" {
			writes.Add(1)
			if !benchmarkWriteMatches(r, step, expectedContent[i]) {
				b.Errorf("Git write for %s does not match expected payload", step.writePath)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.status)
		if _, err := io.WriteString(w, step.body); err != nil {
			b.Errorf("write Git response: %v", err)
		}
	}))
	b.Cleanup(server.Close)
	var git service.FlowGitProvider
	if f.provider == "github" {
		git = gitprovider.NewGitHub(server.URL, "git-token").WithoutResponseSizeLimit()
	} else {
		git = gitprovider.NewGitLab(server.URL, "git-token").WithoutResponseSizeLimit()
	}
	app := fiber.New(fiber.Config{BodyLimit: entity.MaxFlowSize, DisableStartupMessage: true, ErrorHandler: NewAPIErrorHandler(benchmarkBatchLimit), ReadTimeout: 40 * time.Second, WriteTimeout: 40 * time.Second})
	if err := RegisterBatchRoutes(app, service.NewFlows(f.provider, f.repository, git), "service-token", testArchiveRoot, benchmarkBatchLimit); err != nil {
		b.Fatal(err)
	}
	address := listenBatch(b, app)
	client := &http.Client{Timeout: 2 * time.Minute}
	b.Cleanup(client.CloseIdleConnections)
	b.ReportAllocs()
	for b.Loop() {
		calls.Store(0)
		writes.Store(0)
		req, err := http.NewRequestWithContext(b.Context(), http.MethodPost, "http://"+address+batchImportRoute, bytes.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer service-token")
		response, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		var got entity.BatchImportResponse
		err = json.NewDecoder(response.Body).Decode(&got)
		closeErr := response.Body.Close()
		b.StopTimer()
		if err != nil || closeErr != nil || response.StatusCode != http.StatusOK || !reflect.DeepEqual(got, want) {
			b.Fatalf("batch response = HTTP %d, status %q, %d results, decode %v, close %v; want HTTP 200, succeeded, %d matching results", response.StatusCode, got.Status, len(got.Results), err, closeErr, len(want.Results))
		}
		if int(calls.Load()) != len(steps) || int(writes.Load()) != expectedWrites {
			b.Fatalf("Git calls = %d, writes = %d; want %d calls, %d writes", calls.Load(), writes.Load(), len(steps), expectedWrites)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(calls.Load()), "reqs/op")
	b.ReportMetric(float64(writes.Load()), "commits/op")
	b.ReportMetric(float64(len(want.Results)), "flows/op")
}

func benchmarkWriteMatches(r *http.Request, step importStep, expectedContent string) bool {
	var payload struct {
		Branch        string `json:"branch"`
		Message       string `json:"message"`
		SHA           string `json:"sha"`
		Content       string `json:"content"`
		CommitMessage string `json:"commit_message"`
		Actions       []struct {
			Action     string `json:"action"`
			Path       string `json:"file_path"`
			Content    string `json:"content"`
			Encoding   string `json:"encoding"`
			LastCommit string `json:"last_commit_id"`
		} `json:"actions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Branch != importTarget {
		return false
	}
	if step.method == http.MethodPut {
		return payload.Message == step.writeMessage && payload.SHA == step.previousBlob && payload.Content == expectedContent
	}
	if payload.CommitMessage != step.writeMessage || len(payload.Actions) != 1 {
		return false
	}
	operation := "create"
	if step.update {
		operation = "update"
	}
	action := payload.Actions[0]
	return action.Action == operation && action.Path == step.writePath && action.Content == expectedContent && action.Encoding == "base64" && action.LastCommit == step.previousCommit
}
