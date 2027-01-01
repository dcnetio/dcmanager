package command

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testDockerAPIVersion = "1.41"

func TestStorageLaunchModeCompatibility(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		mode    string
		sgx2    bool
		native  bool
		agent   bool
		invalid bool
	}{
		{name: "legacy non-SGX2 keeps agent", mode: "auto", native: true, agent: true},
		{name: "disabled native field ignored", mode: "native", sgx2: true},
		{name: "legacy SGX2", mode: "auto", sgx2: true},
		{name: "remote auto native keeps node report agent", enabled: true, mode: "auto", native: true, agent: true},
		{name: "remote auto TEE", enabled: true, mode: "auto", sgx2: true},
		{name: "remote explicit native on SGX2", enabled: true, mode: "native", sgx2: true, native: true},
		{name: "remote TEE unsupported still needs node agent", enabled: true, mode: "tee", agent: true, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := nativeStorageNodeWith(test.enabled, test.mode, test.sgx2); got != test.native {
				t.Fatalf("native = %v, want %v", got, test.native)
			}
			if got := needsStorageReportAgentWith("registry.example/report:v1", test.sgx2); got != test.agent {
				t.Fatalf("agent = %v, want %v", got, test.agent)
			}
			if err := validateStorageHostModeWith(test.enabled, test.mode, test.sgx2); (err != nil) != test.invalid {
				t.Fatalf("host validation = %v", err)
			}
		})
	}
}

func TestEmptyReportImageSkipsContainer(t *testing.T) {
	for _, sgx2 := range []bool{true, false} {
		if needsStorageReportAgentWith("", sgx2) {
			t.Fatalf("empty image must skip report container, sgx2=%t", sgx2)
		}
	}
}

func TestStorageUpgradeMode(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		mode    string
		sgx2    bool
		want    bool
	}{
		{name: "legacy SGX2", sgx2: true, want: true},
		{name: "legacy native"},
		{name: "auto SGX2", enabled: true, mode: "auto", sgx2: true, want: true},
		{name: "auto native", enabled: true, mode: "auto"},
		{name: "explicit native on SGX2", enabled: true, mode: "native", sgx2: true},
		{name: "explicit TEE", enabled: true, mode: "tee", sgx2: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := storageUsesTEEWith(test.enabled, test.mode, test.sgx2); got != test.want {
				t.Fatalf("TEE upgrade = %v, want %v", got, test.want)
			}
		})
	}
}

type fakeDockerStatusServer struct {
	t             *testing.T
	containerName string
	inspectBody   string
	listAbsent    bool
	inspectCalls  int
}

func (fake *fakeDockerStatusServer) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	fake.t.Helper()
	switch request.URL.Path {
	case "/v" + testDockerAPIVersion + "/containers/json":
		writer.Header().Set("Content-Type", "application/json")
		if fake.listAbsent {
			fmt.Fprint(writer, "[]")
			return
		}
		fmt.Fprintf(writer, `[{"Id":"container-id","Names":["/%s"]}]`, fake.containerName)
	case "/v" + testDockerAPIVersion + "/containers/container-id/json":
		fake.inspectCalls++
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, fake.inspectBody)
	default:
		fake.t.Fatalf("unexpected Docker request: %s %s", request.Method, request.URL.Path)
	}
}

func useFakeDockerStatusServer(t *testing.T, fake *fakeDockerStatusServer) {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Setenv("DOCKER_HOST", server.URL)
	t.Setenv("DOCKER_API_VERSION", testDockerAPIVersion)
}

func TestContainerStatusFunctionsUseDockerInspect(t *testing.T) {
	statusFunctions := []struct {
		name          string
		containerName string
		check         func() (bool, error)
	}{
		{"dcstorage", nodeContainerName, checkDcnodeStatus},
		{"dcchain", chainContainerName, checkDcchainStatus},
		{"pccs", pccsContainerName, checkPccsStatus},
	}
	tests := []struct {
		name         string
		listAbsent   bool
		inspectBody  string
		wantRunning  bool
		wantErr      bool
		wantInspects int
	}{
		{"absent", true, "", false, false, 0},
		{"running", false, `{"Id":"container-id","State":{"Running":true}}`, true, false, 1},
		{"stopped", false, `{"Id":"container-id","State":{"Running":false}}`, false, false, 1},
		{"missing base", false, `{}`, false, true, 1},
		{"missing state", false, `{"Id":"container-id"}`, false, true, 1},
	}
	for _, statusFunction := range statusFunctions {
		for _, test := range tests {
			t.Run(statusFunction.name+"/"+test.name, func(t *testing.T) {
				fake := &fakeDockerStatusServer{
					t:             t,
					containerName: statusFunction.containerName,
					inspectBody:   test.inspectBody,
					listAbsent:    test.listAbsent,
				}
				useFakeDockerStatusServer(t, fake)

				running, err := statusFunction.check()
				if running != test.wantRunning || (err != nil) != test.wantErr {
					t.Fatalf("running=%t err=%v, want running=%t error=%t", running, err, test.wantRunning, test.wantErr)
				}
				if fake.inspectCalls != test.wantInspects {
					t.Fatalf("inspect calls=%d, want %d", fake.inspectCalls, test.wantInspects)
				}
			})
		}
	}
}

func TestBadgerServiceInstanceRejectsMalformedInspect(t *testing.T) {
	tests := []struct {
		name        string
		inspectBody string
	}{
		{"missing base", `{}`},
		{"missing state", `{"Id":"container-id"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeDockerStatusServer{
				t:             t,
				containerName: badgerServiceContainerName,
				inspectBody:   test.inspectBody,
			}
			useFakeDockerStatusServer(t, fake)

			if _, err := badgerServiceInstance(); err == nil || !strings.Contains(err.Error(), "malformed inspect response") {
				t.Fatalf("expected malformed inspect response error, got %v", err)
			}
		})
	}
}

func TestPrepareLocalBadgerStorageOrdering(t *testing.T) {
	var calls []string
	checkBadgerCalls := 0
	checkBadger := func() (bool, error) {
		calls = append(calls, "check-badger")
		checkBadgerCalls++
		return checkBadgerCalls == 1, nil
	}
	checkNode := func() (bool, error) { calls = append(calls, "check-node"); return true, nil }
	stopNode := func() error { calls = append(calls, "stop-node"); return nil }
	stopBadger := func() error { calls = append(calls, "stop-badger"); return nil }

	if err := prepareLocalBadgerStorageWith(checkBadger, checkNode, stopNode, stopBadger); err != nil {
		t.Fatal(err)
	}
	want := []string{"check-badger", "check-node", "stop-node", "stop-badger", "check-badger"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("unexpected local preparation order: got %v want %v", calls, want)
	}
}

func TestPrepareLocalBadgerStorageAbortsBeforeBadgerStop(t *testing.T) {
	var calls []string
	err := prepareLocalBadgerStorageWith(
		func() (bool, error) { calls = append(calls, "check-badger"); return true, nil },
		func() (bool, error) { calls = append(calls, "check-node"); return true, nil },
		func() error { calls = append(calls, "stop-node"); return errors.New("stop failed") },
		func() error { calls = append(calls, "stop-badger"); return nil },
	)
	if err == nil || !reflect.DeepEqual(calls, []string{"check-badger", "check-node", "stop-node"}) {
		t.Fatalf("got err=%v calls=%v", err, calls)
	}
}

func TestStartDcnodeWithStableBadgerInstance(t *testing.T) {
	t.Run("matching generation records after start", func(t *testing.T) {
		var calls []string
		instances := []string{"generation-a", "generation-a"}
		capture := func() (string, error) {
			calls = append(calls, "capture")
			value := instances[0]
			instances = instances[1:]
			return value, nil
		}
		err := startDcnodeWithStableBadgerInstance(capture,
			func() error { calls = append(calls, "start"); return nil },
			func() error { calls = append(calls, "stop"); return nil },
			func(value string) error { calls = append(calls, "record:"+value); return nil },
		)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"capture", "start", "capture", "record:generation-a"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("got %v want %v", calls, want)
		}
	})

	t.Run("changed generation stops without recording", func(t *testing.T) {
		var calls []string
		instances := []string{"generation-a", "generation-b"}
		capture := func() (string, error) {
			calls = append(calls, "capture")
			value := instances[0]
			instances = instances[1:]
			return value, nil
		}
		err := startDcnodeWithStableBadgerInstance(capture,
			func() error { calls = append(calls, "start"); return nil },
			func() error { calls = append(calls, "stop"); return nil },
			func(string) error { calls = append(calls, "record"); return nil },
		)
		if err == nil {
			t.Fatal("expected generation change rejection")
		}
		want := []string{"capture", "start", "capture", "stop"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("got %v want %v", calls, want)
		}
	})
}

func TestReconcileBadgerServiceObservationFailuresDoNotMutate(t *testing.T) {
	unknown := errors.New("observation unavailable")
	tests := []struct {
		name     string
		current  func() (string, error)
		expected func() (string, error)
		service  func() (bool, error)
		node     func() (bool, error)
	}{
		{"container observation", func() (string, error) { return "", unknown }, func() (string, error) { return "generation", nil }, func() (bool, error) { return true, nil }, func() (bool, error) { return true, nil }},
		{"marker observation", func() (string, error) { return "generation", nil }, func() (string, error) { return "", unknown }, func() (bool, error) { return true, nil }, func() (bool, error) { return true, nil }},
		{"service observation", func() (string, error) { return "generation", nil }, func() (string, error) { return "generation", nil }, func() (bool, error) { return false, unknown }, func() (bool, error) { return true, nil }},
		{"node observation", func() (string, error) { return "generation", nil }, func() (string, error) { return "generation", nil }, func() (bool, error) { return true, nil }, func() (bool, error) { return false, unknown }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mutations := 0
			err := reconcileBadgerServiceInstanceWith(test.current, test.expected, test.service, test.node,
				func() error { mutations++; return nil },
				func() error { mutations++; return nil },
			)
			if !errors.Is(err, unknown) || mutations != 0 {
				t.Fatalf("err=%v mutations=%d", err, mutations)
			}
		})
	}
}

func TestReconcileBadgerServiceConfirmedStates(t *testing.T) {
	notExist := &os.PathError{Op: "open", Path: badgerServiceInstanceFile, Err: os.ErrNotExist}
	tests := []struct {
		name     string
		current  func() (string, error)
		expected func() (string, error)
		service  func() (bool, error)
		node     func() (bool, error)
		want     []string
	}{
		{"absent service recovers", func() (string, error) { return "", errBadgerServiceUnavailable }, func() (string, error) { return "generation", nil }, func() (bool, error) { return false, nil }, func() (bool, error) { return true, nil }, []string{"stop", "start"}},
		{"missing marker recovers", func() (string, error) { return "generation", nil }, func() (string, error) { return "", notExist }, func() (bool, error) { return true, nil }, func() (bool, error) { return true, nil }, []string{"stop", "start"}},
		{"stopped service recovers", func() (string, error) { return "", errBadgerServiceUnavailable }, func() (string, error) { return "generation", nil }, func() (bool, error) { return false, nil }, func() (bool, error) { return true, nil }, []string{"stop", "start"}},
		{"generation mismatch recovers", func() (string, error) { return "new", nil }, func() (string, error) { return "old", nil }, func() (bool, error) { return true, nil }, func() (bool, error) { return true, nil }, []string{"stop", "start"}},
		{"equal healthy instance does nothing", func() (string, error) { return "generation", nil }, func() (string, error) { return "generation", nil }, func() (bool, error) { return true, nil }, func() (bool, error) { return true, nil }, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls []string
			err := reconcileBadgerServiceInstanceWith(test.current, test.expected, test.service, test.node,
				func() error { calls = append(calls, "stop"); return nil },
				func() error { calls = append(calls, "start"); return nil },
			)
			if err != nil || !reflect.DeepEqual(calls, test.want) {
				t.Fatalf("err=%v calls=%v want=%v", err, calls, test.want)
			}
		})
	}
}

func TestStopStorageKeepsBadgerRunning(t *testing.T) {
	var stopped []string
	base := "/v" + testDockerAPIVersion + "/containers/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `[{"Id":"node","Names":["/dcstorage"]},{"Id":"badger","Names":["/badger-service"]},{"Id":"upgrade","Names":["/dcupgrade"]}]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			stopped = append(stopped, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DOCKER_HOST", server.URL)
	t.Setenv("DOCKER_API_VERSION", testDockerAPIVersion)
	if err := stopStorageLocked(); err != nil {
		t.Fatal(err)
	}
	if want := []string{base + "node/stop", base + "upgrade/stop"}; !reflect.DeepEqual(stopped, want) {
		t.Fatalf("Docker stop requests = %v, want %v", stopped, want)
	}
}

func TestStopStorageAndBadgerOrdering(t *testing.T) {
	var calls []string
	callback := func(name string, err error) func() error {
		return func() error {
			calls = append(calls, name)
			return err
		}
	}

	t.Run("desired state failure protects Badger", func(t *testing.T) {
		calls = nil
		err := stopStorageAndBadgerWith(callback("state", errors.New("write")), callback("node", nil), callback("badger", nil))
		if err == nil || strings.Join(calls, ",") != "state" {
			t.Fatalf("got err=%v calls=%v", err, calls)
		}
	})

	t.Run("node stop failure protects Badger", func(t *testing.T) {
		calls = nil
		err := stopStorageAndBadgerWith(callback("state", nil), callback("node", errors.New("stop")), callback("badger", nil))
		if err == nil || strings.Join(calls, ",") != "state,node" {
			t.Fatalf("got err=%v calls=%v", err, calls)
		}
	})

	t.Run("success stops Badger last", func(t *testing.T) {
		calls = nil
		if err := stopStorageAndBadgerWith(callback("state", nil), callback("node", nil), callback("badger", nil)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(calls, ","); got != "state,node,badger" {
			t.Fatalf("unexpected order %s", got)
		}
	})
}

func validBadgerConfig() dcstorageBadgerConfig {
	var cfg dcstorageBadgerConfig
	cfg.BadgerService.Enabled = true
	cfg.BadgerService.Mode = "tee"
	cfg.BadgerService.Socket = "/run/dcnetio/badger-service.sock"
	cfg.BadgerService.IPFSLitePath = "/opt/dcnetio/disks/ipfslite"
	return cfg
}

func TestCheckUnixSocketListening(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "badger.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	link := socketPath + "-link"
	if err := os.Symlink(socketPath, link); err != nil {
		t.Fatal(err)
	}
	if err := checkUnixSocketListening(link, time.Second); err == nil {
		t.Fatal("accepted socket symlink")
	}
	if err := checkUnixSocketListening(socketPath, time.Second); err != nil {
		t.Fatalf("listening Unix socket must be healthy: %v", err)
	}
}

func TestCheckUnixSocketListeningRejectsRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "badger.sock")
	if err := os.WriteFile(path, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkUnixSocketListening(path, time.Second); err == nil {
		t.Fatal("regular file must not be treated as a listening Unix socket")
	}
	if running, err := badgerSocketStatus(path); running || err == nil {
		t.Fatalf("invalid socket must surface a probe error: running=%v err=%v", running, err)
	}
	if running, err := badgerSocketStatus(filepath.Join(t.TempDir(), "missing")); running || err != nil {
		t.Fatalf("missing socket: running=%v err=%v", running, err)
	}
}

func TestValidateDcstorageBadgerConfigDisabled(t *testing.T) {
	var cfg dcstorageBadgerConfig
	got, err := validateDcstorageBadgerConfig(cfg, false, "tee")
	if err != nil {
		t.Fatalf("disabled configuration must remain backward compatible: %v", err)
	}
	if got.BadgerService.Enabled {
		t.Fatal("disabled configuration unexpectedly enabled")
	}
}

func TestValidateDcstorageBadgerConfigRejectsEnableMismatch(t *testing.T) {
	cfg := validBadgerConfig()
	cfg.BadgerService.Enabled = false
	_, err := validateDcstorageBadgerConfig(cfg, true, "tee")
	if err == nil || !strings.Contains(err.Error(), "enable mismatch") {
		t.Fatalf("expected enable mismatch, got %v", err)
	}
}

func TestValidateDcstorageBadgerConfigRejectsSocketOutsideRunDir(t *testing.T) {
	cfg := validBadgerConfig()
	cfg.BadgerService.Socket = "/tmp/badger-service.sock"
	_, err := validateDcstorageBadgerConfig(cfg, true, "tee")
	if err == nil {
		t.Fatal("expected socket directory rejection")
	}
}

func TestValidateDcstorageBadgerConfigRejectsRelativeStorePath(t *testing.T) {
	cfg := validBadgerConfig()
	cfg.BadgerService.IPFSLitePath = "ipfslite"
	_, err := validateDcstorageBadgerConfig(cfg, true, "tee")
	if err == nil {
		t.Fatal("expected relative store path rejection")
	}
}

func TestValidateDcstorageBadgerConfigRejectsDifferentAbsoluteStorePath(t *testing.T) {
	cfg := validBadgerConfig()
	cfg.BadgerService.IPFSLitePath = "/opt/dcnetio/disks/other"
	_, err := validateDcstorageBadgerConfig(cfg, true, "tee")
	if err == nil {
		t.Fatal("expected non-ipfslite store path rejection")
	}
}

func TestBadgerServiceModePairing(t *testing.T) {
	for _, managerMode := range []string{"", "auto", "tee", "native"} {
		for _, nodeMode := range []string{"", "auto", "tee", "native"} {
			t.Run(managerMode+"/"+nodeMode, func(t *testing.T) {
				cfg := validBadgerConfig()
				cfg.BadgerService.Mode = nodeMode
				_, err := validateDcstorageBadgerConfig(cfg, true, managerMode)
				expectedManager := managerMode
				if expectedManager == "" {
					expectedManager = "auto"
				}
				expectedNode := nodeMode
				if expectedNode == "" {
					expectedNode = "auto"
				}
				if (err == nil) != (expectedManager == expectedNode) {
					t.Fatalf("mode pairing error = %v", err)
				}
			})
		}
	}
}

func TestBadgerServiceNativeCommandArgsAndValidation(t *testing.T) {
	cfg := validBadgerConfig()
	cfg.BadgerService.Mode = "native"
	if _, err := validateDcstorageBadgerConfig(cfg, true, "native"); err != nil {
		t.Fatal(err)
	}
	got := badgerServiceArgs("native", cfg.BadgerService.Socket, cfg.BadgerService.IPFSLitePath)
	want := []string{"-native", "-socket", cfg.BadgerService.Socket, "-ipfslite", cfg.BadgerService.IPFSLitePath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native args = %#v, want %#v", got, want)
	}
}

func TestBadgerServiceSingleImageEntrypoints(t *testing.T) {
	const image = "registry.example/badger-service:v2"
	for _, mode := range []string{"tee", "native"} {
		t.Run(mode, func(t *testing.T) {
			cfg := badgerServiceContainerConfig(mode, image, "/run/dcnetio/badger-service.sock", badgerServiceStorePath)
			entrypoint := "badger-service"
			wantArgs := []string{"-socket", "/run/dcnetio/badger-service.sock", "-ipfslite", badgerServiceStorePath}
			if mode == "native" {
				entrypoint = "badger-service_native"
				wantArgs = append([]string{"-native"}, wantArgs...)
			}

			if cfg.Image != image || !reflect.DeepEqual([]string(cfg.Entrypoint), []string{entrypoint}) || !reflect.DeepEqual([]string(cfg.Cmd), wantArgs) {
				t.Fatalf("unexpected single-image launch: %+v", cfg)
			}
		})
	}
}

func TestBadgerServiceHostNetworkAndTEEDevices(t *testing.T) {
	for _, test := range []struct {
		mode       string
		wantDevice bool
	}{
		{mode: "tee", wantDevice: true},
		{mode: "native", wantDevice: false},
	} {
		t.Run(test.mode, func(t *testing.T) {
			host := badgerServiceHostConfig(test.mode)
			if host.NetworkMode != "host" {
				t.Fatalf("network mode = %q, want host for shared PCCS localhost and UDS", host.NetworkMode)
			}
			if got := len(host.Resources.Devices) > 0; got != test.wantDevice {
				t.Fatalf("SGX device mappings present = %t, want %t", got, test.wantDevice)
			}
			if len(host.Mounts) != 2 || host.Mounts[0].Target != "/opt/dcnetio/disks" || host.Mounts[1].Target != badgerServiceRunDir {
				t.Fatalf("unexpected service mounts: %+v", host.Mounts)
			}
		})
	}
}

func TestEnsureBadgerRunDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dcnetio")
	unexpected := func() error { t.Fatal("unexpected privileged creation"); return nil }
	if _, err := ensureBadgerRunDir(dir, 1000, unexpected); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory as daemon: %v", err)
	}
	failure := errors.New("tmpfiles failed")
	if _, err := ensureBadgerRunDir(dir, 0, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("creation error: %v", err)
	}
	if _, err := ensureBadgerRunDir(dir, 0, func() error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("creation without directory: %v", err)
	}
	if _, err := ensureBadgerRunDir(dir, 0, func() error { return os.Mkdir(dir, 0710) }); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureBadgerRunDir(dir, 1000, unexpected); err != nil {
		t.Fatal(err)
	}
	link := dir + "-link"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	file := dir + "-file"
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, link, file} {
		if _, err := ensureBadgerRunDir(path, 0, unexpected); err == nil {
			t.Errorf("accepted unsafe path %s", path)
		}
	}
}

func TestBadgerDirectoryOwnership(t *testing.T) {
	const mode = os.ModeDir | os.ModeSetgid | 0710
	if !validBadgerDir(mode, 0, 42, 42) {
		t.Fatal("rejected standard directory")
	}
	for _, m := range []os.FileMode{os.ModeDir | 0755, mode &^ os.ModeSetgid, mode | 0020, mode | 0001, mode &^ os.ModeDir, os.ModeSymlink | 0710} {
		if validBadgerDir(m, 0, 42, 42) {
			t.Errorf("accepted %v", m)
		}
	}
	if validBadgerDir(mode, 1, 42, 42) || validBadgerDir(mode, 0, 0, 42) {
		t.Fatal("accepted wrong owner or group")
	}
}

func TestReconcileRunningBadgerWithoutSocketPreservesSession(t *testing.T) {
	generation := func() (string, error) { return "generation", nil }
	mutate := func() error { t.Fatal("interrupted an existing session"); return nil }
	err := reconcileBadgerServiceInstanceWith(generation, generation, func() (bool, error) { return false, nil }, func() (bool, error) { return true, nil }, mutate, mutate)
	if err == nil || !strings.Contains(err.Error(), "socket unavailable") {
		t.Fatalf("unexpected result: %v", err)
	}
}
