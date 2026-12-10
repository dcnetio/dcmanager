package command

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/dcnetio/dc/config"
	"github.com/dcnetio/dc/util"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	yaml "gopkg.in/yaml.v2"
)

const (
	badgerServiceContainerName = "badger-service"
	badgerServiceRunDir        = "/run/dcnetio"
	badgerServiceStorePath     = "/opt/dcnetio/disks/ipfslite"
	dcstorageConfigPath        = "/opt/dcnetio/etc/dcstorage_config.yaml"
	badgerServiceInstanceFile  = "/opt/dcnetio/data/.badgerserviceinstance"
)

var errBadgerServiceUnavailable = errors.New("badger service is unavailable")

type dcstorageBadgerConfig struct {
	BadgerService struct {
		Enabled      bool   `yaml:"enabled"`
		Mode         string `yaml:"mode"`
		Socket       string `yaml:"socket"`
		IPFSLitePath string `yaml:"ipfslitePath"`
	} `yaml:"badgerService"`
}

func readDcstorageBadgerConfig() (dcstorageBadgerConfig, error) {
	var cfg dcstorageBadgerConfig
	data, err := os.ReadFile(dcstorageConfigPath)
	if err != nil {
		return cfg, fmt.Errorf("read %s: %w", dcstorageConfigPath, err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", dcstorageConfigPath, err)
	}
	return validateDcstorageBadgerConfig(cfg, config.RunningConfig.BadgerServiceEnabled, config.RunningConfig.BadgerServiceMode)
}

func effectiveBadgerServiceMode() string {
	mode := config.RunningConfig.BadgerServiceMode
	if mode == "" || mode == "auto" {
		if util.IsSgx2Support() {
			return "tee"
		}
		return "native"
	}
	return mode
}

func storageUsesTEE() bool {
	return storageUsesTEEWith(config.RunningConfig.BadgerServiceEnabled, config.RunningConfig.BadgerServiceMode, util.IsSgx2Support())
}

func nativeStorageNodeWith(enabled bool, mode string, sgx2 bool) bool {
	if !enabled || mode == "" || mode == "auto" {
		return !sgx2
	}
	return mode == "native"
}

func needsStorageReportAgentWith(enabled bool, sgx2 bool) bool {
	// Native dcstorage may still use dcteereportserver for its node identity;
	// Badger Service native mode only disables attestation for the storage RPC.
	return !sgx2
}

func validateStorageHostModeWith(enabled bool, mode string, sgx2 bool) error {
	if enabled && mode == "tee" && !sgx2 {
		return errors.New("Badger Service TEE mode requires SGX2; use auto or explicit native mode for both configurations on this host")
	}
	return nil
}

func storageUsesTEEWith(enabled bool, mode string, sgx2 bool) bool {
	if !enabled || mode == "" || mode == "auto" {
		return sgx2
	}
	return mode == "tee" && sgx2
}

func validateDcstorageBadgerConfig(cfg dcstorageBadgerConfig, managerEnabled bool, managerMode string) (dcstorageBadgerConfig, error) {
	if managerMode == "" {
		managerMode = "auto"
	}
	if managerMode != "auto" && managerMode != "tee" && managerMode != "native" {
		return cfg, fmt.Errorf("badger service mode must be auto, tee or native")
	}
	if cfg.BadgerService.Enabled != managerEnabled {
		return cfg, fmt.Errorf("badger service enable mismatch: manage_config.yaml=%t, dcstorage_config.yaml=%t", managerEnabled, cfg.BadgerService.Enabled)
	}
	if !managerEnabled {
		return cfg, nil
	}
	if cfg.BadgerService.Mode == "" {
		cfg.BadgerService.Mode = "auto"
	}
	if managerMode == "auto" {
		if cfg.BadgerService.Mode != "auto" {
			return cfg, fmt.Errorf("badger service mode mismatch: automatic manager requires automatic dcstorage mode, got %s", cfg.BadgerService.Mode)
		}
	} else if cfg.BadgerService.Mode != managerMode {
		return cfg, fmt.Errorf("badger service mode mismatch: manage_config.yaml=%s, dcstorage_config.yaml=%s", managerMode, cfg.BadgerService.Mode)
	}
	cfg.BadgerService.Socket = filepath.Clean(cfg.BadgerService.Socket)
	cfg.BadgerService.IPFSLitePath = filepath.Clean(cfg.BadgerService.IPFSLitePath)
	if !filepath.IsAbs(cfg.BadgerService.Socket) || filepath.Dir(cfg.BadgerService.Socket) != badgerServiceRunDir {
		return cfg, fmt.Errorf("badger service socket must be an absolute path directly under %s", badgerServiceRunDir)
	}
	if !filepath.IsAbs(cfg.BadgerService.IPFSLitePath) {
		return cfg, errors.New("badger service ipfslitePath must be absolute")
	}
	if cfg.BadgerService.IPFSLitePath != badgerServiceStorePath {
		return cfg, fmt.Errorf("badger service ipfslitePath must be %s", badgerServiceStorePath)
	}
	return cfg, nil
}

func startBadgerServiceInDocker() error {
	if !config.RunningConfig.BadgerServiceEnabled {
		return prepareLocalBadgerStorage()
	}
	mode := effectiveBadgerServiceMode()
	image := config.RunningConfig.BadgerServiceImage
	if image == "" {
		return errors.New("badgerServiceImage is empty")
	}
	badgerCfg, err := readDcstorageBadgerConfig()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(badgerServiceRunDir, 0700); err != nil {
		return fmt.Errorf("create badger service run directory: %w", err)
	}
	if err := os.Chmod(badgerServiceRunDir, 0700); err != nil {
		return fmt.Errorf("secure badger service run directory: %w", err)
	}
	hostConfig := badgerServiceHostConfig(mode)
	containerConfig := badgerServiceContainerConfig(mode, image, badgerCfg.BadgerService.Socket, badgerCfg.BadgerService.IPFSLitePath)
	if err := util.StartContainer(context.Background(), badgerServiceContainerName, false, containerConfig, hostConfig); err != nil {
		return fmt.Errorf("start badger service container: %w", err)
	}
	return waitForBadgerServiceSocket(badgerCfg.BadgerService.Socket, 30*time.Second)
}

func badgerServiceHostConfig(mode string) *container.HostConfig {
	logConfig := container.LogConfig{Type: "json-file", Config: map[string]string{
		"max-size": "100m",
		"max-file": "3",
	}}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
		NetworkMode:   "host",
		Mounts: []mount.Mount{
			{Type: mount.TypeBind, Source: "/opt/dcnetio/disks", Target: "/opt/dcnetio/disks"},
			{Type: mount.TypeBind, Source: badgerServiceRunDir, Target: badgerServiceRunDir},
		},
		LogConfig: logConfig,
	}
	if mode == "tee" {
		hostConfig.Resources.Devices = []container.DeviceMapping{
			{PathOnHost: "/dev/sgx/enclave", PathInContainer: "/dev/sgx/enclave", CgroupPermissions: "rwm"},
			{PathOnHost: "/dev/sgx/provision", PathInContainer: "/dev/sgx/provision", CgroupPermissions: "rwm"},
		}
	}
	return hostConfig
}

func badgerServiceContainerConfig(mode, image, socketPath, storePath string) *container.Config {
	entrypoint := "badger-service"
	if mode == "native" {
		entrypoint = "badger-service_native"
	}
	return &container.Config{
		Image:      image,
		Entrypoint: []string{entrypoint},
		Cmd:        badgerServiceArgs(mode, socketPath, storePath),
	}
}

func badgerServiceArgs(mode, socketPath, storePath string) []string {
	args := []string{"-socket", socketPath, "-ipfslite", storePath}
	if mode == "native" {
		return append([]string{"-native"}, args...)
	}
	return args
}

func prepareLocalBadgerStorage() error {
	return prepareLocalBadgerStorageWith(
		func() (bool, error) { return checkContainerRunning(badgerServiceContainerName) },
		checkDcnodeStatus,
		stopDcnodeInDocker,
		stopBadgerServiceInDocker,
	)
}

func prepareLocalBadgerStorageWith(checkBadger, checkNode func() (bool, error), stopNode, stopBadger func() error) error {
	badgerRunning, err := checkBadger()
	if err != nil {
		return fmt.Errorf("check old Badger Service before local storage start: %w", err)
	}
	if !badgerRunning {
		return nil
	}
	nodeRunning, err := checkNode()
	if err != nil {
		return fmt.Errorf("check dcstorage before stopping old Badger Service: %w", err)
	}
	if nodeRunning {
		if err := stopNode(); err != nil {
			return fmt.Errorf("stop dcstorage before local storage start: %w", err)
		}
	}
	if err := stopBadger(); err != nil {
		return fmt.Errorf("stop old Badger Service before local storage start: %w", err)
	}
	badgerRunning, err = checkBadger()
	if err != nil {
		return fmt.Errorf("confirm old Badger Service stopped: %w", err)
	}
	if badgerRunning {
		return errors.New("old Badger Service is still running; refusing to open local storage")
	}
	return nil
}

func waitForBadgerServiceSocket(socketPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := checkUnixSocketListening(socketPath, 200*time.Millisecond); err == nil {
			return nil
		} else {
			lastErr = err
		}
		running, inspectErr := checkContainerRunning(badgerServiceContainerName)
		if inspectErr == nil && !running {
			return fmt.Errorf("badger service container exited before socket became ready")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("badger service socket did not become ready within %s: %w", timeout, lastErr)
}

func checkUnixSocketListening(socketPath string, timeout time.Duration) error {
	info, err := os.Stat(socketPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists but is not a Unix socket", socketPath)
	}
	conn, err := net.DialTimeout("unix", socketPath, timeout)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", socketPath, err)
	}
	return conn.Close()
}

func checkBadgerServiceStatus() (bool, error) {
	if !config.RunningConfig.BadgerServiceEnabled {
		return false, nil
	}
	running, err := checkContainerRunning(badgerServiceContainerName)
	if err != nil || !running {
		return false, err
	}
	cfg, err := readDcstorageBadgerConfig()
	if err != nil {
		return false, err
	}
	if err := checkUnixSocketListening(cfg.BadgerService.Socket, 500*time.Millisecond); err != nil {
		// A failed or timed-out UDS probe confirms that the service is not
		// currently accepting requests, so reconciliation may recover it.
		return false, nil
	}
	return true, nil
}

func checkContainerRunning(name string) (bool, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return false, err
	}
	defer cli.Close()
	id, err := findContainerIdByName(name)
	if err != nil {
		return false, err
	}
	if id == "" {
		return false, nil
	}
	resp, err := cli.ContainerInspect(context.Background(), id)
	if err != nil {
		return false, err
	}
	if resp.ContainerJSONBase == nil {
		return false, fmt.Errorf("inspect container %q (%s): malformed inspect response: missing container base", name, id)
	}
	if resp.State == nil {
		return false, fmt.Errorf("inspect container %q (%s): malformed inspect response: missing state", name, id)
	}
	return resp.State.Running, nil
}

func stopBadgerServiceInDocker() error {
	return util.StopContainer(context.Background(), badgerServiceContainerName, 30)
}

func badgerServiceInstance() (string, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return "", err
	}
	defer cli.Close()
	id, err := findContainerIdByName(badgerServiceContainerName)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("%w: container is absent", errBadgerServiceUnavailable)
	}
	resp, err := cli.ContainerInspect(context.Background(), id)
	if err != nil {
		return "", err
	}
	if resp.ContainerJSONBase == nil {
		return "", fmt.Errorf("inspect Badger Service container %q (%s): malformed inspect response: missing container base", badgerServiceContainerName, id)
	}
	if resp.State == nil || !resp.State.Running {
		if resp.State == nil {
			return "", fmt.Errorf("inspect Badger Service container %q (%s): malformed inspect response: missing state", badgerServiceContainerName, id)
		}
		return "", fmt.Errorf("%w: container is not running", errBadgerServiceUnavailable)
	}
	return resp.ID + "@" + resp.State.StartedAt, nil
}

func recordBadgerServiceInstance(instance string) error {
	if err := os.MkdirAll(filepath.Dir(badgerServiceInstanceFile), 0755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(badgerServiceInstanceFile), ".badgerserviceinstance-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0644); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(instance); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, badgerServiceInstanceFile)
}

func stopDcstorageIfBadgerInstanceChanged() error {
	if !config.RunningConfig.BadgerServiceEnabled {
		return nil
	}
	current, err := badgerServiceInstance()
	if err != nil {
		return err
	}
	expected, err := os.ReadFile(badgerServiceInstanceFile)
	if err == nil && string(expected) == current {
		return nil
	}
	running, err := checkDcnodeStatus()
	if err != nil {
		return fmt.Errorf("check dcstorage after Badger Service instance change: %w", err)
	}
	if running {
		log.Warn("Badger Service instance differs from dcstorage session; stopping dcstorage before re-attestation")
		return stopDcnodeInDocker()
	}
	return nil
}

func startDcnodeWithStableBadgerInstance(capture func() (string, error), startNode, stopNode func() error, record func(string) error) error {
	before, err := capture()
	if err != nil {
		return err
	}
	if err := startNode(); err != nil {
		return err
	}
	after, err := capture()
	if err != nil || after != before {
		if stopErr := stopNode(); stopErr != nil {
			return fmt.Errorf("Badger Service generation changed while starting dcstorage; stop dcstorage: %w", stopErr)
		}
		if err != nil {
			return fmt.Errorf("verify Badger Service generation after starting dcstorage: %w", err)
		}
		return errors.New("Badger Service generation changed while starting dcstorage")
	}
	if err := record(before); err != nil {
		if stopErr := stopNode(); stopErr != nil {
			return fmt.Errorf("record Badger Service generation: %v; stop dcstorage: %w", err, stopErr)
		}
		return fmt.Errorf("record Badger Service generation: %w", err)
	}
	return nil
}

// reconcileBadgerServiceInstance makes dcstorage establish a new attested
// session whenever Docker has restarted or replaced Badger Service.
func reconcileBadgerServiceInstance() error {
	return storageLifecycle("", reconcileBadgerServiceInstanceLocked)
}

func reconcileBadgerServiceInstanceLocked() error {
	if !config.RunningConfig.BadgerServiceEnabled || !checkDcnodeCmdState() {
		return nil
	}
	return reconcileBadgerServiceInstanceWith(
		badgerServiceInstance,
		func() (string, error) {
			expected, err := os.ReadFile(badgerServiceInstanceFile)
			return string(expected), err
		},
		checkBadgerServiceStatus,
		checkDcnodeStatus,
		stopDcnodeInDocker,
		startDcStorageNodeLocked,
	)
}

func reconcileBadgerServiceInstanceWith(
	currentInstance, expectedInstance func() (string, error),
	checkService, checkNode func() (bool, error),
	stopNode, startStorage func() error,
) error {
	current, currentErr := currentInstance()
	expected, expectedErr := expectedInstance()
	serviceReady, readyErr := checkService()
	nodeRunning, nodeErr := checkNode()

	if currentErr != nil && !errors.Is(currentErr, errBadgerServiceUnavailable) {
		return fmt.Errorf("observe Badger Service instance: %w", currentErr)
	}
	if expectedErr != nil && !os.IsNotExist(expectedErr) {
		return fmt.Errorf("read recorded Badger Service instance: %w", expectedErr)
	}
	if readyErr != nil {
		return fmt.Errorf("check Badger Service status: %w", readyErr)
	}
	if nodeErr != nil {
		return fmt.Errorf("check dcstorage status: %w", nodeErr)
	}
	if currentErr == nil && expectedErr == nil && serviceReady && nodeRunning && expected == current {
		return nil
	}

	log.Warn("Badger Service instance changed or is unavailable; restarting dcstorage to establish a new attested session")
	if err := stopNode(); err != nil {
		return fmt.Errorf("stop dcstorage after Badger Service change: %w", err)
	}
	if err := startStorage(); err != nil {
		return fmt.Errorf("recover storage stack: %w", err)
	}
	return nil
}
