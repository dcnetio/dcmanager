package util

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ChainSafe/go-schnorrkel"
	"github.com/cosmos/go-bip39"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	logging "github.com/ipfs/go-log/v2"
	"github.com/klauspost/cpuid"
	"github.com/libp2p/go-libp2p/core/crypto"
	specs "github.com/opencontainers/image-spec/specs-go/v1"
)

var log = logging.Logger("dcmanager")

func HttpGet(url string, args ...string) ([]byte, error) {
	client := http.Client{Timeout: 10 * time.Second}
	if len(args) > 0 {
		url += "?" + strings.Join(args, "&")
	}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		buf := new(bytes.Buffer)
		buf.ReadFrom(resp.Body)
		newStr := buf.String()
		return nil, fmt.Errorf("http get err status,statuscode: %d,errmsg: %v", resp.StatusCode, newStr)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("err occur,no data get")
	}
	return body, nil
}

func HttpGetWithoutCheckCert(url string, args ...string) ([]byte, error) {
	//	client := http.Client{Timeout: time.Second}
	if len(args) > 0 {
		url += "?" + strings.Join(args, "&")
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   time.Second}
	//request with out check cert
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dcmanager")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		buf := new(bytes.Buffer)
		buf.ReadFrom(resp.Body)
		newStr := buf.String()
		return nil, fmt.Errorf("http get err status,statuscode: %d,errmsg: %v", resp.StatusCode, newStr)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("err occur,no data get")
	}
	return body, nil
}

func HttpPost(url string, body []byte) ([]byte, error) {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		buf := new(bytes.Buffer)
		buf.ReadFrom(resp.Body)
		newStr := buf.String()
		return nil, fmt.Errorf("http post err status,statuscode: %d,errmsg: %v", resp.StatusCode, newStr)
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("err occur,no data get")
	}
	return body, nil
}

// Obtain random asymmetric encryption and decryption private key
func GetRandomPrivKey() (crypto.PrivKey, error) {
	//Generate mnemonic words
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return nil, err
	}
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, err
	}
	seed, err := schnorrkel.SeedFromMnemonic(mnemonic, "")
	if err != nil {
		return nil, err
	}
	secret := ed25519.NewKeyFromSeed(seed[:32])
	priv, err := crypto.UnmarshalEd25519PrivateKey([]byte(secret))
	if err != nil {
		return nil, err
	}

	return priv, nil

}

// SetupDefaultLoggingConfig sets up a standard logging configuration.
func SetupDefaultLoggingConfig(file string) error {
	c := logging.Config{
		Format: logging.ColorizedOutput,
		Stderr: false,
		Level:  logging.LevelInfo,
	}
	if file != "" {
		if err := os.MkdirAll(filepath.Dir(file), 0777); err != nil {
			return err
		}
		c.File = file
	}
	os.Chmod(file, 0777)
	logging.SetupLogging(c)
	return nil
}

func Sha256sum(filepath string) (checksum string, err error) {
	var f *os.File
	f, err = os.Open(filepath)
	if err != nil {
		return
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	if err != nil {
		return
	}
	checksum = fmt.Sprintf("%x", h.Sum(nil))
	return
}

// create volume
func CreateVolume(ctx context.Context, volumeName string) (*volume.Volume, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("create Docker client: %w", err)
	}
	defer cli.Close()
	volumeList, err := cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Docker volumes: %w", err)
	}
	for _, existing := range volumeList.Volumes {
		if existing != nil && existing.Name == volumeName {
			return existing, nil
		}
	}
	newVolume, err := cli.VolumeCreate(ctx, volume.CreateOptions{Name: volumeName})
	if err != nil {
		return nil, fmt.Errorf("create Docker volume %q: %w", volumeName, err)
	}
	fmt.Printf("create docker volume %s success\n", volumeName)
	return &newVolume, nil
}

func CheckLocalImage(ctx context.Context, image string) error {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer cli.Close()
	_, _, err = cli.ImageInspectWithRaw(ctx, image)
	if err != nil {
		return fmt.Errorf("image %s unavailable locally: %w", image, err)
	}
	return nil
}

type containerAPI interface {
	ImageInspectWithRaw(context.Context, string) (types.ImageInspect, []byte, error)
	ContainerList(context.Context, types.ContainerListOptions) ([]types.Container, error)
	ContainerCreate(context.Context, *container.Config, *container.HostConfig, *network.NetworkingConfig, *specs.Platform, string) (container.CreateResponse, error)
	ContainerInspect(context.Context, string) (types.ContainerJSON, error)
	ContainerStop(context.Context, string, container.StopOptions) error
	ContainerRemove(context.Context, string, types.ContainerRemoveOptions) error
	ContainerStart(context.Context, string, types.ContainerStartOptions) error
}

// StartContainer reuses a same-name container only when all explicitly requested settings match.
func StartContainer(ctx context.Context, containerName string, removeOldFlag bool, config *container.Config, hostConfig *container.HostConfig) (err error) {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return
	}
	defer cli.Close()
	return startContainer(ctx, cli, containerName, removeOldFlag, config, hostConfig)
}

func startContainer(ctx context.Context, cli containerAPI, containerName string, removeOldFlag bool, config *container.Config, hostConfig *container.HostConfig) error {
	containers, err := cli.ContainerList(ctx, types.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	containerID := ""
	for _, existing := range containers {
		for _, name := range existing.Names {
			if name == "/"+containerName {
				containerID = existing.ID
				break
			}
		}
		if containerID != "" {
			break
		}
	}

	if containerID != "" {
		inspected, inspectErr := cli.ContainerInspect(ctx, containerID)
		if inspectErr != nil {
			return inspectErr
		}
		drift := requestedContainerDrift(config, hostConfig, inspected)
		if len(drift) > 0 {
			if !removeOldFlag {
				return fmt.Errorf("container %s configuration drift (%s): recreation required; stop the service and recreate the container", containerName, strings.Join(drift, ", "))
			}
			if _, _, err := cli.ImageInspectWithRaw(ctx, config.Image); err != nil {
				return fmt.Errorf("replacement image %s unavailable locally: %w", config.Image, err)
			}
			if inspected.State != nil && inspected.State.Running {
				if err := cli.ContainerStop(ctx, containerID, container.StopOptions{}); err != nil {
					return fmt.Errorf("stop stale container %s: %w", containerName, err)
				}
			}
			if err := cli.ContainerRemove(ctx, containerID, types.ContainerRemoveOptions{Force: true}); err != nil {
				return fmt.Errorf("remove stale container %s: %w", containerName, err)
			}
			containerID = ""
		} else if inspected.State != nil && inspected.State.Running {
			fmt.Printf("%s is running\r\n", containerName)
			return nil
		}
	}

	if containerID == "" {
		fmt.Printf("creating %s container ...\n", containerName)
		log.Infof("creating %s container ...", containerName)
		resp, createErr := cli.ContainerCreate(ctx, config, hostConfig, nil, nil, containerName)
		if createErr != nil {
			return createErr
		}
		containerID = resp.ID
	}

	execResp, err := cli.ContainerInspect(ctx, containerID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "inspect %s container fail,err: %v\r\n", containerName, err)
		log.Infof("inspect %s container fail,err: %v", containerName, err)
		return err
	}
	if execResp.State == nil || !execResp.State.Running {
		fmt.Printf("starting %s  ...\n", containerName)
		log.Infof("starting %s  ...\n", containerName)
		if err := cli.ContainerStart(ctx, containerID, types.ContainerStartOptions{}); err != nil {
			fmt.Fprintf(os.Stderr, "start %s fail,err: %v\r\n", containerName, err)
			log.Infof("start %s fail,err: %v", containerName, err)
			return err
		}
		fmt.Printf("start %s success\r\n", containerName)
		log.Infof("start %s success", containerName)
	} else {
		fmt.Printf("%s is running\r\n", containerName)
	}
	return nil
}

func requestedContainerDrift(config *container.Config, hostConfig *container.HostConfig, inspected types.ContainerJSON) []string {
	var drift []string
	if inspected.Config == nil || inspected.HostConfig == nil {
		return []string{"inspect configuration unavailable"}
	}
	if config.Image != "" && config.Image != inspected.Config.Image {
		drift = append(drift, "image")
	}
	if config.Cmd != nil && !reflect.DeepEqual([]string(config.Cmd), []string(inspected.Config.Cmd)) {
		drift = append(drift, "cmd")
	}
	if config.Entrypoint != nil && !reflect.DeepEqual([]string(config.Entrypoint), []string(inspected.Config.Entrypoint)) {
		drift = append(drift, "entrypoint")
	}
	if config.User != "" && config.User != inspected.Config.User {
		drift = append(drift, "user")
	}
	if hostConfig.NetworkMode != "" && hostConfig.NetworkMode != inspected.HostConfig.NetworkMode {
		drift = append(drift, "network")
	}
	if hostConfig.RestartPolicy.Name != "" && !reflect.DeepEqual(hostConfig.RestartPolicy, inspected.HostConfig.RestartPolicy) {
		drift = append(drift, "restart policy")
	}
	if hostConfig.Mounts != nil && !reflect.DeepEqual(sortedMountSpecs(hostConfig.Mounts), sortedMountSpecs(inspected.HostConfig.Mounts)) {
		drift = append(drift, "mounts")
	}
	if hostConfig.Resources.Devices != nil && !reflect.DeepEqual(sortedDeviceSpecs(hostConfig.Resources.Devices), sortedDeviceSpecs(inspected.HostConfig.Resources.Devices)) {
		drift = append(drift, "devices")
	}
	return drift
}

func sortedMountSpecs(mounts []mount.Mount) []string {
	specs := make([]string, 0, len(mounts))
	for _, item := range mounts {
		propagation := mount.Propagation("")
		if item.Type == mount.TypeBind {
			propagation = mount.PropagationRPrivate
			if item.BindOptions != nil && item.BindOptions.Propagation != "" {
				propagation = item.BindOptions.Propagation
			}
		}
		specs = append(specs, fmt.Sprintf("%s|%s|%s|%t|%s|%s", item.Type, item.Source, item.Target, item.ReadOnly, item.Consistency, propagation))
	}
	sort.Strings(specs)
	return specs
}

func sortedDeviceSpecs(devices []container.DeviceMapping) []string {
	specs := make([]string, 0, len(devices))
	for _, item := range devices {
		specs = append(specs, item.PathOnHost+"|"+item.PathInContainer+"|"+item.CgroupPermissions)
	}
	sort.Strings(specs)
	return specs
}

// stop container
func StopContainer(ctx context.Context, containerName string, waitTimeout int) (err error) {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return
	}
	defer cli.Close()
	containers, err := cli.ContainerList(context.Background(), types.ContainerListOptions{})
	if err != nil {
		return
	}
	containerId := ""
	for _, container := range containers {
		for _, name := range container.Names {
			if name == "/"+containerName {
				containerId = container.ID
				break
			}
		}
	}
	if containerId != "" {
		fmt.Printf("stopping %s  ...\r\n", containerName)
		log.Infof("stopping %s  ...", containerName)
		if err = cli.ContainerStop(ctx, containerId, container.StopOptions{Timeout: &waitTimeout}); err != nil {
			fmt.Fprintf(os.Stderr, "stop %s  fail,err: %v\r\n", containerName, err)
			log.Infof("stop %s  fail,err: %v", containerName, err)
			return
		}
	} else {
		fmt.Printf("%s  is not running\r\n", containerName)
		log.Infof("no need stop, %s  is not running", containerName)
	}
	return
}

func RemoveContainer(ctx context.Context, containerName string) error {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer cli.Close()
	return removeContainer(ctx, cli, containerName)
}

func removeContainer(ctx context.Context, cli containerAPI, containerName string) error {
	containers, err := cli.ContainerList(ctx, types.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	for _, item := range containers {
		for _, name := range item.Names {
			if name != "/"+containerName {
				continue
			}
			inspected, err := cli.ContainerInspect(ctx, item.ID)
			if err != nil {
				return fmt.Errorf("inspect %s container: %w", containerName, err)
			}
			if inspected.ContainerJSONBase == nil || inspected.State == nil {
				return fmt.Errorf("inspect container %q (%s): malformed inspect response", containerName, item.ID)
			}
			if inspected.State.Running {
				fmt.Printf("stopping %s  ...\r\n", containerName)
				if err := cli.ContainerStop(ctx, item.ID, container.StopOptions{}); err != nil {
					return fmt.Errorf("stop %s container: %w", containerName, err)
				}
			}
			fmt.Printf("removing container %s  ...\r\n", containerName)
			if err := cli.ContainerRemove(ctx, item.ID, types.ContainerRemoveOptions{Force: true}); err != nil {
				return fmt.Errorf("remove %s container: %w", containerName, err)
			}
			break
		}
	}
	fmt.Printf("remove container %s  success\r\n", containerName)
	return nil
}

// RemoveVolume removes a volume
func RemoveVolume(ctx context.Context, volumeName string) (err error) {
	// Determine whether the volume exists
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return
	}
	defer cli.Close()
	volumes, err := cli.VolumeList(context.Background(), volume.ListOptions{})
	if err != nil {
		return
	}
	volumeId := ""
	for _, volume := range volumes.Volumes {
		if volume.Name == volumeName {
			volumeId = volume.Name
			break
		}
	}
	if volumeId != "" {
		fmt.Printf("removing volume %s  ...\r\n", volumeName)
		log.Infof("removing volume %s  ...", volumeName)
		if err = cli.VolumeRemove(ctx, volumeId, true); err != nil {
			fmt.Fprintf(os.Stderr, "remove volume %s  fail,err: %v\r\n", volumeName, err)
			log.Infof("remove volume %s  fail,err: %v", volumeName, err)
			return err
		}
	}
	// Prompt removal successful
	fmt.Printf("remove volume %s  success\r\n", volumeName)
	return
}

// Generate random string
func RandStringBytes(n int) string {
	rn := rand.New(rand.NewSource(time.Now().UnixNano()))
	const letterBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, n)
	for i := range b {
		b[i] = letterBytes[rn.Intn(len(letterBytes))]
	}
	return string(b)
}

// PrintMemUsage outputs the current, total and OS memory being used. As well as the number
// of garage collection cycles completed.
func PrintMemUsage() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	// For info on each, see: https://golang.org/pkg/runtime/#MemStats
	log.Infof("Alloc = %v MiB", bToMb(m.Alloc))
	log.Infof("\tTotalAlloc = %v MiB", bToMb(m.TotalAlloc))
	log.Infof("\tSys = %v MiB", bToMb(m.Sys))
	log.Infof("\tNumGC = %v\n", m.NumGC)
}

func bToMb(b uint64) uint64 {
	return b / 1024 / 1024
}

// if cpu support sgx, return true
func IsSgxSupport() bool {
	return cpuid.CPU.SGX.SGX1Supported || cpuid.CPU.SGX.SGX2Supported
}

// if cpu support sgx2, return true
func IsSgx2Support() bool {
	return cpuid.CPU.SGX.SGX2Supported
}

// Get the epc size of cpu
func GetEpcSize() uint64 {
	epcSize := uint64(0)
	for _, section := range cpuid.CPU.SGX.EPCSections {
		if epcSize < section.EPCSize {
			epcSize = section.EPCSize
		}
	}
	return epcSize/1024/1024/1024 + 1 //The unit is g
}
