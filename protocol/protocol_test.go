package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// IDs of the golden frames.
const (
	reqID = "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b"
	resID = "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
)

// golden are the values that the golden files hold, by file name.
// monitorTime is the time of the monitoring commands' golden files.
var monitorTime = time.Date(2026, 12, 8, 16, 1, 9, 637773264, time.UTC)

// The image digests of the monitoring commands' golden files: the one
// that rec_web is pinned to, and the one before it.
const (
	digest    = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
	oldDigest = "sha256:5d3b8d6a1ee0f8e3c8c4a7bb2f0b5f2a1b9f61e3b4c3f0e1d2c3b4a5f6e7d8c9"
)

// monitorService is a service of the monitoring commands' golden files.
var monitorService = protocol.Service{
	ID: "9uw3nzucftmtiknwwdcfa4f44", Name: "rec_web", Stack: new("rec"), Image: "registry:5000/whoami:v1.12.0",
	ImageDigest: new(digest), Mode: "replicated", Replicas: protocol.ServiceReplicas{Running: 2, Desired: 2},
	Update: &protocol.UpdateStatus{State: "completed", Message: "update completed", StartedAt: &monitorTime,
		CompletedAt: &monitorTime},
	CreatedAt: monitorTime, UpdatedAt: monitorTime,
	Ports:    []protocol.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8001, PublishMode: "ingress"}},
	Networks: []string{"rec_default"},
}

var golden = map[string]any{
	"frame_request.json": protocol.Frame{
		V: 1, Type: protocol.TypeRequest, ID: reqID, Cmd: protocol.CmdSwarmListNodes, TimeoutMS: 15000,
		Payload: json.RawMessage(`{}`),
	},
	"frame_response.json": protocol.Frame{
		V: 1, Type: protocol.TypeResponse, ID: resID, Re: reqID, OK: protocol.Bool(true),
		Payload: json.RawMessage(`{"nodes":[]}`),
	},
	"frame_response_error.json": protocol.Frame{
		V: 1, Type: protocol.TypeResponse, ID: resID, Re: reqID, OK: protocol.Bool(false),
		Error: &protocol.Error{Code: protocol.CodeNotManager, Message: "this node isn't a manager", Retryable: true},
	},
	"frame_stream.json": protocol.Frame{
		V: 1, Type: protocol.TypeStream, ID: resID, Re: reqID, Seq: 7, Payload: json.RawMessage(`{"line":"x"}`),
	},
	"frame_stream_end.json": protocol.Frame{
		V: 1, Type: protocol.TypeStreamEnd, ID: resID, Re: reqID, OK: protocol.Bool(true), Payload: json.RawMessage(`{}`),
	},
	"frame_stream_end_error.json": protocol.Frame{
		V: 1, Type: protocol.TypeStreamEnd, ID: resID, Re: reqID, OK: protocol.Bool(false),
		Error: &protocol.Error{Code: protocol.CodeCancelled, Message: "the request was cancelled"},
	},
	"frame_credit.json": protocol.Frame{V: 1, Type: protocol.TypeCredit, Re: reqID, N: 16},
	"frame_cancel.json": protocol.Frame{V: 1, Type: protocol.TypeCancel, Re: reqID},
	"frame_input.json": protocol.Frame{
		V: 1, Type: protocol.TypeInput, Re: reqID, Payload: json.RawMessage(`{"data":"bHMK"}`),
	},
	"frame_event.json": protocol.Frame{
		V: 1, Type: protocol.TypeEvent, ID: resID, Name: protocol.EventTelemetryReport, Payload: json.RawMessage(`{}`),
	},
	"hello.json": protocol.Hello{
		WorkerVersion:    "1.4.0",
		ProtocolVersions: []int{1},
		Capabilities:     []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes},
		Facts:            facts,
	},
	"welcome.json": protocol.Welcome{
		ProtocolVersion:     1,
		MasterVersion:       "1.4.0",
		WorkerID:            "019ae182-3c00-7a1b-8c2d-000000000001",
		ServerID:            "019ae182-3c00-7a1b-8c2d-000000000002",
		ProjectID:           "019ae182-3c00-7a1b-8c2d-000000000003",
		TelemetryIntervalMS: 5000,
		Limits:              protocol.DefaultLimits,
	},
	"welcome_bare_metal.json": protocol.Welcome{
		ProtocolVersion: 1, MasterVersion: "1.4.0", WorkerID: "019ae182-3c00-7a1b-8c2d-000000000001",
		ServerID: "019ae182-3c00-7a1b-8c2d-000000000002", ProjectID: "019ae182-3c00-7a1b-8c2d-000000000003",
		ClusterType: protocol.ProjectBareMetal, TelemetryIntervalMS: 5000, Limits: protocol.DefaultLimits,
	},
	"docker_list_containers_response.json": protocol.ContainerList{Items: []protocol.Container{{
		ID: strings.Repeat("c0", 32), Name: "shop-web-1", Image: "registry:5000/whoami:v1.12.0", State: "running",
		Health: "healthy", Ports: []protocol.ContainerPort{
			{HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}, {ContainerPort: 9000, Protocol: "tcp"}},
		RestartCount: new(2), CreatedAt: monitorTime, StartedAt: &monitorTime,
		ComposeProject: "shop", ComposeService: "web",
	}, {
		ID: strings.Repeat("d1", 32), Name: "backup", Image: "busybox", State: "exited", ExitCode: new(1),
		Ports: []protocol.ContainerPort{}, CreatedAt: monitorTime, StartedAt: &monitorTime, FinishedAt: &monitorTime,
	}}, Truncated: true},
	"docker_restart_container_request.json": protocol.ContainerRequest{ContainerID: strings.Repeat("c0", 32)},
	"docker_container_logs_request.json": protocol.ContainerLogsRequest{ContainerID: strings.Repeat("c0", 32),
		Tail: new(100), Since: &monitorTime, Follow: true, Streams: []string{protocol.StreamStdout, protocol.StreamStderr}},
	"docker_container_session_request.json": protocol.SessionRequest{ContainerID: strings.Repeat("c0", 32),
		Command: []string{"sh"}, TTY: true, Size: &protocol.TermSize{Cols: 80, Rows: 24}},
	"telemetry_report_restarting.json": protocol.TelemetryReport{CollectedAt: monitorTime,
		RestartingContainers: []protocol.RestartingContainer{{ID: strings.Repeat("c0", 32), Name: "shop-web-1"}},
		Errors:               []protocol.CollectorError{}},
	"facts.json":                         facts,
	"core_get_capabilities_request.json": protocol.GetCapabilitiesRequest{},
	"swarm_deploy_stack_request.json": protocol.DeployStackRequest{
		Stack: "hello", RevisionNumber: 3, ContentHash: strings.Repeat("ab", 32),
		Compose: "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n",
		Env:     map[string]string{"TAG": "1.10"},
		Objects: []protocol.DeployObject{
			{Kind: protocol.ObjectConfig, Key: "app", Name: "hello_app_0123456789ab", Data: []byte("level: debug\n")},
			{Kind: protocol.ObjectSecret, Key: "db_password", Name: "hello_db_password_ba9876543210", Label: "DB_PASSWORD",
				Data: []byte("fake-password")},
		},
		RegistryAuth: []protocol.RegistryAuth{{Host: "registry:5000", Username: "fake-user", Password: "fake-password"}},
	},
	"swarm_deploy_stack_output.json": protocol.DeployOutput{Text: "Creating service hello_web\n"},
	"swarm_deploy_stack_end.json": protocol.DeployEnd{ExitCode: 0, RemovedObjects: []protocol.RemovedObject{
		{Kind: protocol.ObjectConfig, Name: "hello_app_fedcba987654"},
	}},
	"swarm_remove_stack_request.json": protocol.RemoveStackRequest{Stack: "hello"},
	"swarm_remove_stack_end.json": protocol.RemoveStackEnd{Removed: protocol.Removed{
		Services: []string{"hello_web"}, Networks: []string{"hello_default"},
		Configs: []string{"hello_app_0123456789ab"}, Secrets: []string{"hello_db_password_ba9876543210"},
	}},
	"swarm_empty_request.json":               protocol.Empty{},
	"swarm_list_stack_services_request.json": protocol.StackRequest{Stack: "hello"},
	"swarm_get_service_request.json":         protocol.ServiceRequest{ServiceID: "9uw3nzucftmtiknwwdcfa4f44"},
	"swarm_list_service_tasks_request.json":  protocol.ServiceTasksRequest{ServiceID: "9uw3nzucftmtiknwwdcfa4f44", IncludeHistory: true},
	"swarm_get_cluster_health_response.json": protocol.ClusterHealth{
		ClusterID: "9w1x1gqu3wmbaoe4buv14nsue", CreatedAt: &monitorTime,
		Nodes:    protocol.NodeCounts{Total: 3, Ready: 2, Down: 1},
		Managers: protocol.Managers{Total: 1, Reachable: 1},
		Leader:   &protocol.Leader{NodeID: "uunprmqb9l06eipl0fwtdbpkh", Hostname: "vm-1"},
		Quorum:   true,
	},
	"swarm_get_cluster_health_no_quorum_response.json": protocol.ClusterHealth{
		ClusterID: "9w1x1gqu3wmbaoe4buv14nsue", CreatedAt: &monitorTime,
		Nodes: protocol.NodeCounts{Total: 3, Unknown: 3}, Managers: protocol.Managers{Total: 3},
		Error: new("The swarm does not have a leader. It's possible that too few managers are online. " +
			"Make sure more than half of the managers are online."),
	},
	"swarm_list_nodes_response.json": protocol.NodeList{Items: []protocol.Node{{
		ID: "uunprmqb9l06eipl0fwtdbpkh", Hostname: "vm-1", Role: "manager", Availability: "active", State: "ready",
		Address: "10.213.0.11", EngineVersion: "29.10.1", Platform: protocol.Platform{OS: "linux", Arch: "arm64"},
		Resources: protocol.Resources{NanoCPUs: 7000000000, MemoryBytes: 12529000448},
		Labels:    map[string]string{"mylab.server_id": "01a24bdc-dadd-7792-a69a-f638e5026a7d"}, Leader: true,
		Reachability: new("reachable"), CreatedAt: monitorTime, UpdatedAt: monitorTime,
	}}},
	"swarm_list_stacks_response.json": protocol.StackList{Items: []protocol.Stack{
		{Name: "left", Networks: 1},
		{Name: "rec", Services: 2, Networks: 1, Configs: 1, Secrets: 1, Replicas: protocol.Replicas{Running: 5, Desired: 5}},
	}},
	"swarm_list_services_truncated_response.json": protocol.ServiceList{Items: []protocol.Service{monitorService}, Truncated: true},
	"swarm_get_service_response.json": protocol.ServiceDetail{
		Service:  monitorService,
		Mounts:   []protocol.Mount{{Type: "volume", Source: "rec_data", Target: "/data"}},
		Configs:  []protocol.FileRef{{Name: "rec_app", Target: "/etc/app.conf"}},
		Secrets:  []protocol.FileRef{{Name: "rec_pw", Target: "db_password"}},
		EnvNames: []string{"API_TOKEN", "GREETING"}, Labels: map[string]string{"team": "lab"},
		Constraints: []string{"node.role==worker"},
		Resources: protocol.ServiceResources{Limits: &protocol.Resources{NanoCPUs: 500000000, MemoryBytes: 67108864},
			Reservations: &protocol.Resources{MemoryBytes: 16777216}},
		RestartPolicy: &protocol.RestartPolicy{Condition: "on-failure", Delay: new("5s"), MaxAttempts: new(uint64(3))},
		UpdateConfig: &protocol.UpdateConfig{Parallelism: 1, Delay: "2s", FailureAction: "pause", Monitor: "5s",
			Order: "start-first"},
		Version: 1779, PreviousImage: new("registry:5000/whoami:v1.12.0"), PreviousImageDigest: new(oldDigest),
	},
	// A rolling update: a task runs the new digest, and one the old.
	"swarm_list_service_tasks_response.json": protocol.TaskList{Items: []protocol.Task{{
		ID: "ivn5ve6yfkdmpxeha5kbwllb0", Slot: 1, NodeID: "zamfsamcynkb625cun5cuyfz3", NodeHostname: "vm-2",
		ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad", DesiredState: "running",
		State: "running", Message: "started", ExitCode: new(0), CreatedAt: monitorTime, UpdatedAt: monitorTime,
		ImageDigest: new(digest),
	}, {
		ID: "jmgk9mmosxtl2a53ceb2c2p43", Slot: 2, NodeID: "uunprmqb9l06eipl0fwtdbpkh", NodeHostname: "vm-1",
		ContainerID: "5e1f0c6bd0a2c9e8f7a6b5c4d3e2f1a0b9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4", DesiredState: "running",
		State: "running", Message: "started", ExitCode: new(0), CreatedAt: monitorTime, UpdatedAt: monitorTime,
		ImageDigest: new(oldDigest),
	}}},
	// A service that isn't pinned, as after a deploy that couldn't reach
	// the registry, and a service's detail without a previous spec.
	"swarm_list_services_unpinned_response.json": protocol.ServiceList{Items: []protocol.Service{unpinnedService}},
	"swarm_get_service_unpinned_response.json": protocol.ServiceDetail{
		Service: unpinnedService, Mounts: []protocol.Mount{},
		Configs: []protocol.FileRef{}, Secrets: []protocol.FileRef{}, EnvNames: []string{}, Command: []string{},
		Args: []string{}, Labels: map[string]string{}, Constraints: []string{}, Version: 12,
	},
	"swarm_service_logs_request.json": protocol.ServiceLogsRequest{
		ServiceID: "9uw3nzucftmtiknwwdcfa4f44", Tail: new(100), Since: &monitorTime, Follow: true,
		Streams: []string{protocol.StreamStdout, protocol.StreamStderr},
	},
	"swarm_service_logs_item.json": protocol.LogBatch{Lines: []protocol.LogLine{
		{TS: monitorTime, Stream: protocol.StreamStdout, TaskID: "5gi2diwj95tbncavzamudu4id", NodeID: "uunprmqb9l06eipl0fwtdbpkh",
			Text: "one"},
		{TS: monitorTime, Stream: protocol.StreamStdout, TaskID: "5gi2diwj95tbncavzamudu4id", NodeID: "uunprmqb9l06eipl0fwtdbpkh",
			Text: "xxxx", Partial: true},
	}},
	"swarm_service_logs_end.json": protocol.LogsEnd{Lines: 11, Bytes: 102466},
	// A node whose part Docker couldn't serve (LOG-03).
	"swarm_service_logs_warning_item.json": protocol.LogBatch{Lines: []protocol.LogLine{}, Warnings: []protocol.LogWarning{{
		NodeID: "zamfsamcynkb625cun5cuyfz3", NodeHostname: "vm-2",
		Tasks: []protocol.LogTask{{ID: "ivn5ve6yfkdmpxeha5kbwllb0",
			ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad"}},
		Reason: protocol.LogNodeUnavailable, Message: "Docker can't reach the node: node zamfsamcynkb625cun5cuyfz3 is not available",
	}}},
	"swarm_task_logs_request.json": protocol.TaskLogsRequest{
		TaskID: "ivn5ve6yfkdmpxeha5kbwllb0", ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad",
		Tail: new(100), Since: &monitorTime, Streams: []string{protocol.StreamStdout, protocol.StreamStderr},
	},
	"swarm_get_task_request.json": protocol.TaskRequest{TaskID: "5gi2diwj95tbncavzamudu4id"},
	"swarm_get_task_response.json": protocol.TaskInfo{
		ID: "5gi2diwj95tbncavzamudu4id", ServiceID: "9uw3nzucftmtiknwwdcfa4f44", ServiceName: "hello_web", Slot: 1,
		NodeID:      "uunprmqb9l06eipl0fwtdbpkh",
		ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad", State: "running",
		DesiredState: "running",
	},
	"swarm_container_session_request.json": protocol.SessionRequest{
		TaskID: "5gi2diwj95tbncavzamudu4id", ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad",
		Command: []string{"sh"}, TTY: true, Size: &protocol.TermSize{Cols: 120, Rows: 40},
	},
	"swarm_container_session_input_data.json":   protocol.SessionInput{Data: []byte("ls -l\r")},
	"swarm_container_session_input_resize.json": protocol.SessionInput{Resize: &protocol.TermSize{Cols: 100, Rows: 30}},
	"swarm_container_session_input_eof.json":    protocol.SessionInput{EOF: true},
	"swarm_container_session_started.json":      protocol.SessionOutput{Started: true},
	"swarm_container_session_item.json": protocol.SessionOutput{Stream: protocol.SessionStdout,
		Data: []byte("total 0\r\n")},
	"swarm_container_session_end.json": protocol.SessionEnd{ExitCode: 0},
	"swarm_refresh_service_request.json": protocol.RefreshServiceRequest{
		ServiceID:    "9uw3nzucftmtiknwwdcfa4f44",
		RegistryAuth: []protocol.RegistryAuth{{Host: "registry:5000", Username: "fake-user", Password: "fake-password"}},
	},
	"swarm_refresh_service_output.json": protocol.DeployOutput{Text: "update: completed: update completed\n"},
	"swarm_refresh_service_end.json": protocol.RefreshServiceEnd{
		Image: "registry:5000/whoami:latest", DigestBefore: new(oldDigest), DigestAfter: new(digest), Changed: true,
	},
	"swarm_refresh_service_unchanged_end.json": protocol.RefreshServiceEnd{
		Image: "registry:5000/whoami:latest", DigestBefore: new(digest), DigestAfter: new(digest),
	},
	"swarm_restart_service_request.json": protocol.RestartServiceRequest{ServiceID: "9uw3nzucftmtiknwwdcfa4f44"},
	"swarm_restart_service_end.json":     protocol.RestartServiceEnd{ForceUpdate: 2},
	"swarm_preview_stack_request.json": protocol.PreviewStackRequest{
		Stack: "hello", Compose: "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n",
		Env:          map[string]string{"TAG": "v1.12.0"},
		Objects:      []protocol.PreviewObject{{Kind: protocol.ObjectConfig, Key: "app", Name: "hello_app_0123456789ab"}},
		RegistryAuth: []protocol.RegistryAuth{{Host: "registry:5000", Username: "fake-user", Password: "fake-password"}},
	},
	"swarm_preview_stack_response.json": protocol.StackPreview{
		Services: []protocol.ServicePreview{{
			Name: "hello_web", Action: protocol.PreviewUpdate, Restart: protocol.RestartYes,
			Reasons: []string{"its image's tag names another digest now"},
			Changes: []protocol.FieldChange{{Field: "image", Before: []string{"registry:5000/whoami:v1.12.0@" + oldDigest},
				After: []string{"registry:5000/whoami:v1.12.0@" + digest}}},
			Image: &protocol.ImagePreview{Image: "registry:5000/whoami:v1.12.0", Running: new("registry:5000/whoami:v1.12.0"),
				RunningDigest: new(oldDigest), Digest: new(digest), TagMoved: true},
		}, {
			Name: "hello_old", Action: protocol.PreviewRemove, Restart: protocol.RestartNo, Reasons: []string{},
			Changes: []protocol.FieldChange{},
		}},
		Networks: []protocol.ObjectPreview{},
		Configs:  []protocol.ObjectPreview{{Name: "hello_app_0123456789ab", Action: protocol.PreviewCreate}},
		Secrets:  []protocol.ObjectPreview{},
		Warnings: []string{},
	},
	"telemetry_report.json": protocol.TelemetryReport{
		CollectedAt:   time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
		UptimeSeconds: new(int64(86400)),
		CPU:           &protocol.CPU{Cores: 4, Percent: 12.5, Load1: 0.5, Load5: 0.25, Load15: 0.125},
		Memory:        &protocol.Memory{Total: 8 << 30, Used: 2 << 30, Available: 6 << 30},
		Swap:          &protocol.Swap{Total: 1 << 30},
		// #204: the disks, once each, the data root's marked, and a stack's
		// volume whose directory is missing.
		Filesystems: []protocol.Filesystem{
			{Path: "/", Total: 64 << 30, Used: 16 << 30, Free: 48 << 30, Device: "/dev/sda1", Type: "ext4", DockerDataRoot: true},
			{Path: "/srv/media", Total: 400 << 30, Used: 300 << 30, Free: 100 << 30, Device: "/dev/sdb", Type: "ext4"},
		},
		MissingVolumes: []protocol.MissingVolume{{Name: "media_config", Stack: "media", Device: "/srv/media/config"}},
		Network:        &protocol.Network{RxBytesPerSec: 1024, TxBytesPerSec: 512},
		Interfaces: []protocol.Interface{
			{Name: "eth0", MAC: "02:42:0a:d5:00:0b", Kind: protocol.InterfaceHost, Up: true,
				Addresses: []string{"10.213.0.11/24", "fe80::42:aff:fed5:b/64"}, RxBytesPerSec: 1024, TxBytesPerSec: 512},
			{Name: "docker0", MAC: "02:42:ac:11:00:01", Kind: protocol.InterfaceDocker, Addresses: []string{"172.17.0.1/16"}},
			{Name: "docker_gwbridge", MAC: "02:42:0a:00:00:01", Kind: protocol.InterfaceDocker, Up: true,
				Addresses: []string{"172.18.0.1/16"}, RxBytesPerSec: 64, TxBytesPerSec: 32},
			{Name: "lo", Kind: protocol.InterfaceLoopback, Up: true, Addresses: []string{"127.0.0.1/8", "::1/128"},
				RxBytesPerSec: 8, TxBytesPerSec: 8},
		},
		InterfacesOmitted: new(0),
		Containers:        &protocol.Containers{Running: 3, Total: 5},
		Errors:            []protocol.CollectorError{},
	},
	// The interfaces' collector failed.
	"telemetry_report_interfaces_failed.json": protocol.TelemetryReport{
		CollectedAt: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
		Network:     &protocol.Network{RxBytesPerSec: 1024, TxBytesPerSec: 512},
		Errors: []protocol.CollectorError{
			{Collector: "interfaces", Message: "the addresses of eth0: netlinkrib: permission denied"},
		},
	},
	"telemetry_report_errors.json": protocol.TelemetryReport{
		CollectedAt: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
		CPU:         &protocol.CPU{Cores: 4, Percent: 12.5, Load1: 0.5, Load5: 0.25, Load15: 0.125},
		Errors: []protocol.CollectorError{
			{Collector: "containers", Message: "docker: the engine doesn't answer"},
		},
	},
	"core_capabilities.json": protocol.Capabilities{
		WorkerVersion: "1.4.0",
		Capabilities:  []string{protocol.CmdCoreGetCapabilities},
		Facts:         facts,
	},

	// The Kubernetes driver's (K8S-03).
	"k8s_facts.json": protocol.Facts{
		Hostname: "vm-5", OS: "linux", Arch: "arm64",
		MachineID: "6f9e2c1d5a0b3f8e4d7c2b1a0f9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e",
		Docker:    protocol.DockerFacts{State: protocol.DockerAbsent},
		Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesReady, NodeName: "vm-5", ControlPlane: true,
			ServerVersion: "v1.37.3+k3s1", VersionSupported: true},
	},
	"k8s_cluster_health_response.json": protocol.KubeClusterHealth{
		ServerVersion: "v1.37.3+k3s1", VersionSupported: true, Ready: protocol.KubeCheck{OK: true},
		Nodes: protocol.KubeNodeCounts{Total: 3, Ready: 2, NotReady: 1},
		ControlPlane: []protocol.KubeControlPlaneNode{{Name: "vm-5", Ready: "True", Roles: []string{"control-plane", "etcd"},
			KubeletVersion: "v1.37.3+k3s1", Etcd: &protocol.KubeCheck{OK: true, Message: "Node is a voting etcd member"}}},
		Etcd:           &protocol.KubeCheck{OK: true},
		IngressClasses: []protocol.KubeClass{{Name: "traefik", Default: true}},
		StorageClasses: []protocol.KubeClass{{Name: "local-path", Default: true}, {Name: "nfs"}},
	},
	"k8s_list_nodes_response.json": protocol.KubeNodeList{Items: []protocol.KubeNode{{
		Name: "vm-5", CreatedAt: monitorTime, Labels: map[string]string{"mylab.server_id": "srv-1"},
		Roles:      []string{"control-plane", "etcd"},
		Conditions: []protocol.KubeCondition{{Type: "Ready", Status: "True", Reason: "KubeletReady", LastTransitionTime: &monitorTime}},
		InternalIP: "10.213.0.15", KubeletVersion: "v1.37.3+k3s1", OSImage: "Debian GNU/Linux 13 (trixie)",
		Addresses:        []protocol.KubeNodeAddress{{Type: "InternalIP", Address: "10.213.0.15"}, {Type: "Hostname", Address: "vm-5"}},
		PodCIDRs:         []string{"10.42.0.0/24"},
		ContainerRuntime: "containerd://2.1.5-k3s1", Capacity: map[string]string{"cpu": "4", "memory": "8Gi"},
		Allocatable: map[string]string{"cpu": "4", "memory": "8Gi"}, Taints: []protocol.KubeTaint{},
		Metrics: &protocol.KubeNodeMetrics{CPUMillicores: 383, MemoryBytes: 1785696256},
	}, {
		Name: "vm-6", CreatedAt: monitorTime, Labels: map[string]string{}, Roles: []string{},
		Conditions: []protocol.KubeCondition{}, Capacity: map[string]string{}, Allocatable: map[string]string{},
		Taints: []protocol.KubeTaint{{Key: "dedicated", Value: "db", Effect: "NoSchedule"}},
	}}, MetricsError: "", Truncated: false},
	"k8s_list_namespaces_response.json": protocol.KubeNamespaceList{Items: []protocol.KubeNamespace{
		{Name: "web", Phase: "Active", Labels: map[string]string{"kubernetes.io/metadata.name": "web"}, CreatedAt: monitorTime,
			Workloads: new(2), Pods: new(3), PodsNotReady: new(1)},
	}},
	"k8s_namespace_tree_request.json": protocol.KubeNamespaceRequest{Namespace: "web"},
	"k8s_namespace_tree_response.json": protocol.KubeNamespaceTree{
		Namespace: "web", ClusterDomain: "cluster.local",
		Workloads: []protocol.KubeWorkload{{Kind: "Deployment",
			KubeMeta: protocol.KubeMeta{Name: "api", CreatedAt: monitorTime, ManagedBy: "mylab", ResourceID: "res-1"},
			Ready:    1, Desired: 1, Images: []string{"nginx:1.29"},
			Conditions: []protocol.KubeCondition{{Type: "Available", Status: "True", Reason: "MinimumReplicasAvailable",
				LastTransitionTime: &monitorTime}},
			Pods: []protocol.KubePod{{KubeMeta: protocol.KubeMeta{Name: "api-7d9-a", CreatedAt: monitorTime}, Phase: "Running",
				Ready: 1, Containers: 1, Node: "vm-5", IP: "10.42.0.7", Reason: new("")}}}, {Kind: "CronJob",
			KubeMeta: protocol.KubeMeta{Name: "backup", CreatedAt: monitorTime}, Images: []string{"busybox:1.38.0"},
			Schedule: "0 3 * * *", Pods: []protocol.KubePod{}, Conditions: []protocol.KubeCondition{},
			Jobs: []protocol.KubeWorkload{{Kind: "Job",
				KubeMeta: protocol.KubeMeta{Name: "backup-1", CreatedAt: monitorTime}, Ready: 1, Desired: 1,
				Images: []string{"busybox:1.38.0"}, Pods: []protocol.KubePod{}, Conditions: []protocol.KubeCondition{}}}}},
		Services: []protocol.KubeService{{KubeMeta: protocol.KubeMeta{Name: "api", CreatedAt: monitorTime}, Type: "ClusterIP",
			ClusterIP: "10.43.0.10", Ports: []protocol.KubeServicePort{{Name: "http", Protocol: "TCP", Port: 80, TargetPort: "8080"}},
			Pods: []string{"api-7d9-a"}, ReadyEndpoints: 1}},
		Ingresses: []protocol.KubeIngress{{KubeMeta: protocol.KubeMeta{Name: "api", CreatedAt: monitorTime}, Class: "traefik",
			Hosts: []string{"api.example.com"}, Paths: []protocol.KubeIngressPath{{Host: "api.example.com", Path: "/",
				Service: "api", Port: "80"}}, TLSHosts: []string{"api.example.com"}}},
		Objects: []protocol.KubeObjectRef{{Version: "v1", Kind: "ConfigMap",
			KubeMeta: protocol.KubeMeta{Name: "settings", CreatedAt: monitorTime}}},
		Standalone: []protocol.KubePod{},
		Unlisted:   []string{"gadgets.example.com: forbidden"},
	},
	"k8s_get_pod_request.json": protocol.KubePodRequest{Namespace: "web", Name: "api-7d9-a"},
	"k8s_get_pod_response.json": protocol.KubePodDetail{
		Namespace: "web", KubeMeta: protocol.KubeMeta{Name: "api-7d9-a", CreatedAt: monitorTime},
		Labels: map[string]string{"app": "api"}, Phase: "Running", Node: "vm-5", IPs: []string{"10.42.0.7"},
		Conditions:     []protocol.KubeCondition{{Type: "Ready", Status: "True", LastTransitionTime: &monitorTime}},
		InitContainers: []protocol.KubeContainer{},
		Containers: []protocol.KubeContainer{{Name: "app", Image: "nginx:1.29", ImageID: "docker.io/library/nginx@" + digest,
			Ready: true, Restarts: 1, State: "running", StartedAt: &monitorTime,
			LastTermination: &protocol.KubeTermination{Reason: "OOMKilled", ExitCode: 137, FinishedAt: &monitorTime}}},
		Owners: []protocol.KubeOwner{{Kind: "ReplicaSet", Name: "api-7d9"}, {Kind: "Deployment", Name: "api"}},
		Events: []protocol.KubeEvent{{Type: "Normal", Reason: "Pulled", Message: "Container image already present",
			Count: 2, First: &monitorTime, Last: &monitorTime, Source: "kubelet"}},
	},
	"k8s_get_object_request.json": protocol.KubeObjectRequest{Group: "apps", Version: "v1", Kind: "Deployment",
		Namespace: "web", Name: "api"},
	"k8s_get_object_response.json": protocol.KubeObject{YAML: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n"},
	"k8s_logs_request.json": protocol.KubeLogsRequest{Namespace: "web", Pod: "api-7d9-a", Container: "app", Follow: true,
		Tail: new(100), Since: &monitorTime, Timestamps: true},
	"k8s_logs_item.json": protocol.LogBatch{Lines: []protocol.LogLine{{TS: monitorTime, Stream: protocol.StreamCombined,
		Text: "GET / 200"}}},
	"k8s_create_namespace_request.json": protocol.KubeNamespaceSpec{Name: "shop", ProjectID: "019b1e2a-3c00-7a1b-8c2d-3e4f5a6b7c8d",
		NamespaceID: "019b1e2a-4d00-7a1b-8c2d-3e4f5a6b7c8e"},
	"k8s_create_namespace_response.json": protocol.KubeNamespaceCreated{Created: true},
	"k8s_delete_namespace_response.json": protocol.KubeNamespaceDeleted{Existed: true},
	"k8s_apply_request.json": protocol.KubeApplyRequest{ProjectID: "p1", ResourceID: "r1", RevisionNumber: 2,
		Namespaces: []string{"shop"}, Kinds: []protocol.KubeGroupKind{{Kind: "ConfigMap"}}, Objects: []json.RawMessage{json.RawMessage(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","namespace":"shop"}}`)}},
	"k8s_apply_end.json": protocol.KubeApplyEnd{
		Applied: []protocol.KubeObjectID{{Kind: "ConfigMap", Namespace: "shop", Name: "a"}},
		Pruned:  []protocol.KubeObjectID{{Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "old"}},
		Kept:    []protocol.KubeObjectID{{Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"}}},
	"k8s_dry_run_response.json": protocol.KubePreview{Objects: []protocol.KubePreviewObject{
		{KubeObjectID: protocol.KubeObjectID{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"},
			Action: protocol.KubeChanged, Changes: []protocol.KubeChange{{Path: "spec.replicas", Before: "1", After: "2"}},
			Warnings: []string{`would violate PodSecurity "restricted:latest": runAsNonRoot != true`}},
		{KubeObjectID: protocol.KubeObjectID{Kind: "Secret", Namespace: "shop", Name: "db"}, Action: protocol.KubeChanged,
			Keys: []string{"password"}}},
		Pruned: []protocol.KubeObjectID{}, Kept: []protocol.KubeObjectID{}},
	"k8s_workload_logs_request.json": protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "Deployment", Name: "web",
		Follow: true, Tail: new(100)},
	"k8s_workload_logs_batch.json": protocol.LogBatch{Lines: []protocol.LogLine{{TS: monitorTime, Stream: protocol.StreamCombined,
		Text: "ready", Pod: "web-7d9-a", Container: "web"}}},
	"k8s_refresh_workload_request.json": protocol.KubeRefreshRequest{ProjectID: "p1", ResourceID: "r1", Namespace: "shop",
		Kind: "Deployment", Name: "web", Registries: []protocol.KubeRegistry{{Host: "registry:5000", Insecure: true,
			Username: "lab", Password: "secret"}}},
	"k8s_refresh_workload_end.json": protocol.KubeRefreshEnd{Changed: true, Images: []protocol.KubeRefreshedImage{{
		Container: "web", Image: "registry:5000/web:1", Before: new("sha256:" + strings.Repeat("a", 64)),
		Digest: "sha256:" + strings.Repeat("b", 64)}}},
	"k8s_restart_workload_request.json": protocol.KubeRestartRequest{ProjectID: "p1", ResourceID: "r1", Namespace: "shop",
		Kind: "Deployment", Name: "web"},
	"k8s_restart_workload_end.json": protocol.KubeRestartEnd{RestartedAt: "2026-12-15T10:00:00Z"},
	"k8s_remove_request.json": protocol.KubeRemoveRequest{ProjectID: "p1", ResourceID: "r1", Namespaces: []string{"shop"},
		Kinds: []protocol.KubeGroupKind{{Kind: "Service"}, {Kind: "PersistentVolumeClaim"}}},
	"k8s_apply_request_cluster_scoped.json": protocol.KubeApplyRequest{ProjectID: "p1", ResourceID: "r1", RevisionNumber: 3,
		Namespaces: []string{"shop"}, Kinds: []protocol.KubeGroupKind{{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}},
		ClusterKinds: []protocol.KubeGroupKind{{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}}, Adopt: true,
		Objects: []json.RawMessage{json.RawMessage(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.example.com"}}`)}},
	"k8s_remove_request_crds.json": protocol.KubeRemoveRequest{ProjectID: "p1", ResourceID: "r1", Namespaces: []string{"shop"},
		Kinds: []protocol.KubeGroupKind{{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}}, DeleteCRDs: true},
	"k8s_object_owners_request.json": protocol.KubeObjectOwnersRequest{ProjectID: "p1", Objects: []protocol.KubeObjectID{
		{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition", Name: "widgets.example.com"},
		{Kind: "ConfigMap", Namespace: "shop", Name: "a"}}},
	"k8s_object_owners_response.json": protocol.KubeObjectOwners{Objects: []protocol.KubeObjectOwner{{
		KubeObjectID: protocol.KubeObjectID{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition", Name: "widgets.example.com"},
		Managed:      true, ProjectID: "p2", ResourceID: "r9"}},
		NotPermitted: []protocol.KubeGroupKind{{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}}},
	"k8s_remove_end.json": protocol.KubeRemoveEnd{Removed: []protocol.KubeObjectID{{Kind: "Service", Namespace: "shop", Name: "web"}},
		Kept: []protocol.KubeObjectID{{Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"}}},
	"k8s_exec_request.json": protocol.KubeExecRequest{Namespace: "web", Pod: "api-7d9-a", Container: "app",
		Command: []string{"sh"}, TTY: true, Size: &protocol.TermSize{Cols: 120, Rows: 40}},
}

// unpinnedService is a service whose image isn't pinned, with no ports and
// no networks.
var unpinnedService = protocol.Service{
	ID: "i78f5aql10k3nyqh0wjhbjsmz", Name: "plain", Image: "registry:5000/busybox:1.38.0", Mode: "replicated",
	Replicas: protocol.ServiceReplicas{Running: 1, Desired: 1}, CreatedAt: monitorTime, UpdatedAt: monitorTime,
	Ports: []protocol.Port{}, Networks: []string{},
}

// olderWorker are payloads as a worker older than a field sends them,
// without it, by file name, and the values that they decode to: the field
// is null, without an error. Unlike golden's, these files are never
// rewritten, since they're what an older worker sends.
var olderWorker = map[string]any{
	// Before MON-05: no ports and no networks in the lists, which the
	// detail always had.
	"older_worker_swarm_list_services_no_ports_response.json": protocol.ServiceList{Items: []protocol.Service{{
		ID: "9uw3nzucftmtiknwwdcfa4f44", Name: "rec_web", Stack: new("rec"), Image: "registry:5000/whoami:v1.12.0",
		ImageDigest: new(digest), Mode: "replicated", Replicas: protocol.ServiceReplicas{Running: 2, Desired: 2},
		Update: &protocol.UpdateStatus{State: "completed", Message: "update completed", StartedAt: &monitorTime,
			CompletedAt: &monitorTime},
		CreatedAt: monitorTime, UpdatedAt: monitorTime,
	}}, Truncated: true},
	// Before MON-04: no image digests either.
	"older_worker_swarm_list_services_response.json": protocol.ServiceList{Items: []protocol.Service{{
		ID: "9uw3nzucftmtiknwwdcfa4f44", Name: "rec_web", Stack: new("rec"), Image: "registry:5000/whoami:v1.12.0",
		Mode: "replicated", Replicas: protocol.ServiceReplicas{Running: 2, Desired: 2},
		Update: &protocol.UpdateStatus{State: "completed", Message: "update completed", StartedAt: &monitorTime,
			CompletedAt: &monitorTime},
		CreatedAt: monitorTime, UpdatedAt: monitorTime,
	}}, Truncated: true},
	"older_worker_swarm_get_service_response.json": protocol.ServiceDetail{
		Service: protocol.Service{
			ID: "9uw3nzucftmtiknwwdcfa4f44", Name: "rec_web", Stack: new("rec"), Image: "registry:5000/whoami:v1.12.0",
			Mode: "replicated", Replicas: protocol.ServiceReplicas{Running: 2, Desired: 2},
			Update: &protocol.UpdateStatus{State: "completed", Message: "update completed", StartedAt: &monitorTime,
				CompletedAt: &monitorTime},
			CreatedAt: monitorTime, UpdatedAt: monitorTime,
			Ports:    []protocol.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8001, PublishMode: "ingress"}},
			Networks: []string{"rec_default"},
		},
		Mounts:   []protocol.Mount{{Type: "volume", Source: "rec_data", Target: "/data"}},
		Configs:  []protocol.FileRef{{Name: "rec_app", Target: "/etc/app.conf"}},
		Secrets:  []protocol.FileRef{{Name: "rec_pw", Target: "db_password"}},
		EnvNames: []string{"API_TOKEN", "GREETING"}, Labels: map[string]string{"team": "lab"},
		Constraints: []string{"node.role==worker"},
		Resources: protocol.ServiceResources{Limits: &protocol.Resources{NanoCPUs: 500000000, MemoryBytes: 67108864},
			Reservations: &protocol.Resources{MemoryBytes: 16777216}},
		RestartPolicy: &protocol.RestartPolicy{Condition: "on-failure", Delay: new("5s"), MaxAttempts: new(uint64(3))},
		UpdateConfig: &protocol.UpdateConfig{Parallelism: 1, Delay: "2s", FailureAction: "pause", Monitor: "5s",
			Order: "start-first"},
		Version: 1779,
	},
	// Before WRK-07: no interfaces.
	"older_worker_telemetry_report.json": protocol.TelemetryReport{
		CollectedAt:   time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
		UptimeSeconds: new(int64(86400)),
		CPU:           &protocol.CPU{Cores: 4, Percent: 12.5, Load1: 0.5, Load5: 0.25, Load15: 0.125},
		Memory:        &protocol.Memory{Total: 8 << 30, Used: 2 << 30, Available: 6 << 30},
		Swap:          &protocol.Swap{Total: 1 << 30},
		Filesystems: []protocol.Filesystem{
			{Path: "/", Total: 64 << 30, Used: 16 << 30, Free: 48 << 30},
			{Path: "/var/lib/docker", Total: 64 << 30, Used: 16 << 30, Free: 48 << 30},
		},
		Network:    &protocol.Network{RxBytesPerSec: 1024, TxBytesPerSec: 512},
		Containers: &protocol.Containers{Running: 3, Total: 5},
		Errors:     []protocol.CollectorError{},
	},
	// Before WRK-08: no machine ID, and no Docker state; nor, before
	// K8S-03, Kubernetes.
	"older_worker_facts.json": protocol.Facts{
		Hostname: "vm-1", OS: "linux", Arch: "amd64", EngineID: "8f6c1f0e-2b1d-4c2a-9e3f-6a5b4c3d2e1f",
		EngineVersion: "29.1.0", DockerCLIVersion: "29.1.0",
		Swarm: protocol.SwarmFacts{
			State: "active", NodeID: "uunprmqb9l06eipl0fwtdbpkh", ClusterID: "w1bn3dq1q2xq8f1t1l5x0z9yc",
			IsManager: true, ControlAvailable: true,
		},
	},
	"older_worker_swarm_list_service_tasks_response.json": protocol.TaskList{Items: []protocol.Task{{
		ID: "ivn5ve6yfkdmpxeha5kbwllb0", Slot: 2, NodeID: "zamfsamcynkb625cun5cuyfz3", NodeHostname: "vm-2",
		ContainerID: "c073a0328509e055f68bfc3487abbbacb8144ece81eb2d8ea784bf36a17effad", DesiredState: "running",
		State: "running", Message: "started", ExitCode: new(0), CreatedAt: monitorTime, UpdatedAt: monitorTime,
	}}},
}

// facts are the host's facts of the golden files.
var facts = protocol.Facts{
	Hostname:         "vm-1",
	OS:               "linux",
	Arch:             "amd64",
	MachineID:        "5e8d1b0c4f9a2e7d3c6b1a0f9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d",
	Docker:           protocol.DockerFacts{State: protocol.DockerReady},
	EngineID:         "8f6c1f0e-2b1d-4c2a-9e3f-6a5b4c3d2e1f",
	EngineVersion:    "29.1.0",
	DockerCLIVersion: "29.1.0",
	Swarm: protocol.SwarmFacts{
		State: "active", NodeID: "uunprmqb9l06eipl0fwtdbpkh", ClusterID: "w1bn3dq1q2xq8f1t1l5x0z9yc",
		IsManager: true, ControlAvailable: true,
	},
	Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesAbsent},
}

// Every golden file round-trips: its value marshals to it byte for byte,
// and it unmarshals to its value. A frame's file is a valid frame.
func TestGolden(t *testing.T) {
	for name, v := range golden {
		path := filepath.Join("testdata", name)
		got, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		if *update {
			if err := os.WriteFile(path, got, 0o644); err != nil { //nolint:gosec // G306: test data.
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path) //nolint:gosec // G304: a golden file of the table above.
		if err != nil {
			t.Fatalf("%v: run go test ./protocol -run TestGolden -update", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: marshals to\n%s\nwant\n%s", name, got, want)
		}
		back := reflect.New(reflect.TypeOf(v))
		if err := json.Unmarshal(want, back.Interface()); err != nil || !reflect.DeepEqual(back.Elem().Interface(), v) {
			t.Errorf("%s: unmarshals to %+v, %v; want %+v", name, back.Elem().Interface(), err, v)
		}
		if f, ok := v.(protocol.Frame); ok {
			decoded, err := protocol.Decode(want)
			if err != nil || !reflect.DeepEqual(decoded, f) {
				t.Errorf("%s: Decode = %+v, %v", name, decoded, err)
			}
			encoded, err := protocol.Encode(f)
			if err != nil || !bytes.Equal(append(encoded, '\n'), want) {
				t.Errorf("%s: Encode = %s, %v", name, encoded, err)
			}
		}
	}
	// Every type of frame has a golden file.
	types := map[protocol.FrameType]bool{}
	for _, v := range golden {
		if f, ok := v.(protocol.Frame); ok {
			types[f.Type] = true
		}
	}
	for _, typ := range []protocol.FrameType{
		protocol.TypeRequest, protocol.TypeResponse, protocol.TypeStream, protocol.TypeStreamEnd,
		protocol.TypeCredit, protocol.TypeCancel, protocol.TypeInput, protocol.TypeEvent,
	} {
		if !types[typ] {
			t.Errorf("no golden file of a %s frame", typ)
		}
	}
}

// An older worker's payloads, without the fields that it doesn't know,
// decode, with those fields null.
func TestOlderWorker(t *testing.T) {
	for name, v := range olderWorker {
		b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: a file of the table above.
		if err != nil {
			t.Fatal(err)
		}
		back := reflect.New(reflect.TypeOf(v))
		if err := json.Unmarshal(b, back.Interface()); err != nil || !reflect.DeepEqual(back.Elem().Interface(), v) {
			t.Errorf("%s: unmarshals to %+v, %v; want %+v", name, back.Elem().Interface(), err, v)
		}
	}
}

// A frame with fields that it doesn't know decodes: later minor versions
// may add some.
func TestDecodeUnknownFields(t *testing.T) {
	f, err := protocol.Decode([]byte(`{"v":1,"type":"cancel","re":"` + reqID + `","priority":"high","x":{"y":[1]}}`))
	if err != nil || f.Type != protocol.TypeCancel || f.Re != reqID {
		t.Errorf("Decode = %+v, %v", f, err)
	}
}

// Decode refuses what isn't a valid frame of version 1, with a protocol
// error.
func TestDecodeRefuses(t *testing.T) {
	ok := `"ok":true`
	for _, frame := range []string{
		``, `null`, `[]`, `"x"`, `{"v":1,"type":"cancel","re":"` + reqID + `"} {}`,
		`{"v":2,"type":"cancel","re":"` + reqID + `"}`,
		`{"type":"cancel","re":"` + reqID + `"}`,
		`{"v":1,"type":"telepathy","re":"` + reqID + `"}`,
		`{"v":1,"type":"cancel"}`,
		`{"v":1,"type":"cancel","re":"not-an-id"}`,
		`{"v":1,"type":"cancel","re":"6F1C2A3B-4D5E-4F60-8A7B-9C0D1E2F3A4B"}`,
		`{"v":1,"type":"cancel","re":"` + reqID + `","id":"` + resID + `"}`,
		`{"v":1,"type":"request","id":"` + reqID + `","cmd":"swarm.list_nodes"}`,
		`{"v":1,"type":"request","id":"` + reqID + `","cmd":"swarm.list_nodes","timeout_ms":-1}`,
		`{"v":1,"type":"request","id":"` + reqID + `","timeout_ms":100}`,
		`{"v":1,"type":"request","id":"` + reqID + `","cmd":"x","timeout_ms":100,"re":"` + resID + `"}`,
		`{"v":1,"type":"response","id":"` + resID + `","re":"` + reqID + `"}`,
		`{"v":1,"type":"response","id":"` + resID + `","re":"` + reqID + `","ok":false}`,
		`{"v":1,"type":"response","id":"` + resID + `","re":"` + reqID + `",` + ok + `,"error":{"code":"busy"}}`,
		`{"v":1,"type":"response","id":"` + resID + `","re":"` + reqID + `","ok":false,"error":{"message":"x"}}`,
		`{"v":1,"type":"stream","id":"` + resID + `","re":"` + reqID + `"}`,
		`{"v":1,"type":"stream","id":"` + resID + `","re":"` + reqID + `","seq":0}`,
		`{"v":1,"type":"stream_end","id":"` + resID + `","re":"` + reqID + `","seq":3,` + ok + `}`,
		`{"v":1,"type":"credit","re":"` + reqID + `"}`,
		`{"v":1,"type":"credit","re":"` + reqID + `","n":0}`,
		`{"v":1,"type":"input","re":"` + reqID + `"}`,
		`{"v":1,"type":"input","re":"` + reqID + `","payload":null}`,
		`{"v":1,"type":"event","id":"` + resID + `"}`,
		`{"v":1,"type":"event","id":"` + resID + `","name":"hello","error":{"code":"x"}}`,
		`{"v":1,"type":"cancel","re":"` + reqID + `","payload":{}}`,
		`{"v":"1","type":"cancel","re":"` + reqID + `"}`,
	} {
		if f, err := protocol.Decode([]byte(frame)); !protocol.IsViolation(err) {
			t.Errorf("Decode(%s) = %+v, %v; want a protocol error", frame, f, err)
		}
	}
}

// IDs are random version-4 UUIDs.
func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := protocol.NewID()
		f := protocol.Frame{V: 1, Type: protocol.TypeCancel, Re: id}
		if err := f.Validate(); err != nil || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) || seen[id] {
			t.Fatalf("NewID() = %s, %v", id, err)
		}
		seen[id] = true
	}
}

// Errors match by their codes.
func TestError(t *testing.T) {
	err := error(protocol.Errorf(protocol.CodeBusy, "%d requests in flight", 64))
	if !errors.Is(err, &protocol.Error{Code: protocol.CodeBusy}) || errors.Is(err, &protocol.Error{Code: protocol.CodeInternal}) ||
		err.Error() != "busy: 64 requests in flight" {
		t.Errorf("the error %v doesn't match by its code", err)
	}
}

// The commands are those of DESIGN §9.4, each once.
func TestCommands(t *testing.T) {
	if len(protocol.Commands) != 38 || len(slices.Compact(slices.Sorted(slices.Values(protocol.Commands)))) != 38 {
		t.Errorf("the commands are %v, want the 38 of DESIGN §9.4, each once", protocol.Commands)
	}
	design, err := os.ReadFile(filepath.Join("..", "docs", "DESIGN.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range protocol.Commands {
		if !bytes.Contains(design, []byte("| `"+c+"` |")) {
			t.Errorf("%s isn't in DESIGN §9.4", c)
		}
	}
}

// A worker serves a runtime's commands in the projects of its types alone:
// docker's in a bare-metal project, swarm's and k8s's in none without a
// cluster, and docker's never for a master that doesn't say the type.
func TestServesProject(t *testing.T) {
	for clusterType, want := range map[string][]string{
		"": {"core", "swarm", "k8s"}, "swarm": {"core", "swarm", "k8s"}, "kubernetes": {"core", "swarm", "k8s"},
		"bare-metal": {"core", "docker"}, "database": {"core"}, "another": {"core"},
	} {
		for _, cmd := range protocol.Commands {
			namespace, _, _ := strings.Cut(cmd, ".")
			if got := protocol.ServesProject(clusterType, cmd); got != slices.Contains(want, namespace) {
				t.Errorf("a %q project's worker serves %s: %v", clusterType, cmd, got)
			}
		}
	}
}

// FuzzDecode decodes anything without a panic: a frame that it returns
// without an error is valid, and encodes back.
func FuzzDecode(f *testing.F) {
	for _, v := range golden {
		b, _ := json.Marshal(v)
		f.Add(b)
	}
	f.Add([]byte(`{"v":1,"type":"credit","re":"` + reqID + `","n":1e400}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		frame, err := protocol.Decode(b)
		if err != nil {
			if !protocol.IsViolation(err) {
				t.Fatalf("Decode(%q) = %v, which isn't a protocol error", b, err)
			}
			return
		}
		if _, err := protocol.Encode(frame); err != nil {
			t.Fatalf("Decode(%q) = %+v, which doesn't encode: %v", b, frame, err)
		}
	})
}

// A service's fields that older workers leave out keep, in their since
// tags, the version that added them (INV-03), as SemVer, without build
// metadata.
func TestAddedFields(t *testing.T) {
	want := []protocol.Added{{Field: "image_digest", Since: "0.1.0-dev.98"}, {Field: "ports", Since: "0.1.0-dev.117"},
		{Field: "networks", Since: "0.1.0-dev.117"}}
	for _, v := range []any{protocol.Service{}, &protocol.Service{}} {
		if got := protocol.AddedFields(v); !slices.Equal(got, want) {
			t.Errorf("AddedFields(%T) = %v, want %v", v, got, want)
		}
	}
	// The namespaces' counts, and the workloads' conditions (K8S-07).
	k8s := []protocol.Added{{Field: "workloads", Since: "0.2.1-rc.2.dev.1"}, {Field: "pods", Since: "0.2.1-rc.2.dev.1"},
		{Field: "pods_not_ready", Since: "0.2.1-rc.2.dev.1"}}
	if got := protocol.AddedFields(protocol.KubeNamespace{}); !slices.Equal(got, k8s) {
		t.Errorf("a namespace's added fields are %v, want %v", got, k8s)
	}
	if got := protocol.AddedFields(protocol.KubeWorkload{}); !slices.Equal(got, []protocol.Added{{Field: "conditions",
		Since: "0.2.1-rc.2.dev.1"}}) {
		t.Errorf("a workload's added fields are %v", got)
	}
	// The cluster's classes (K8S-11).
	if got := protocol.AddedFields(protocol.KubeClusterHealth{}); !slices.Equal(got, []protocol.Added{
		{Field: "ingress_classes", Since: "0.2.1-rc.6.dev.4"}, {Field: "storage_classes", Since: "0.2.1-rc.6.dev.4"}}) {
		t.Errorf("the cluster health's added fields are %v", got)
	}
	// The cluster's DNS domain (#223).
	if got := protocol.AddedFields(protocol.KubeNamespaceTree{}); !slices.Equal(got, []protocol.Added{
		{Field: "cluster_domain", Since: "0.6.0-rc.2.dev.21"}}) {
		t.Errorf("a namespace tree's added fields are %v", got)
	}
	// The hosts that an Ingress's TLS serves (UI-53).
	if got := protocol.AddedFields(protocol.KubeIngress{}); !slices.Equal(got, []protocol.Added{
		{Field: "tls_hosts", Since: "0.7.0-rc.1.dev.16"}}) {
		t.Errorf("an Ingress's added fields are %v", got)
	}
	if got := protocol.AddedFields(protocol.Node{}); got != nil {
		t.Errorf("a node's added fields are %v", got)
	}
	if got := protocol.AddedFields("x"); got != nil {
		t.Errorf("a string's added fields are %v", got)
	}
}
