package command

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dcnetio/dc/blockchain"
	"github.com/dcnetio/dc/config"
	"github.com/dcnetio/dc/util"
	"github.com/dcnetio/go-substrate-rpc-client/v4/types/codec"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	goversion "github.com/hashicorp/go-version"
	logging "github.com/ipfs/go-log/v2"
	"github.com/mitchellh/go-ps"
	mbase "github.com/multiformats/go-multibase"
)

const dcStorageListenPort = 6667
const dcUpgradeListenPort = 6666

const nodeContainerName = "dcstorage"
const chainContainerName = "dcchain"
const upgradeContainerName = "dcupgrade"
const teeReportServerContainerName = "teereportserver"
const pccsContainerName = "dcpccs"
const pccsHealthURL = "https://localhost:8081/sgx/certification/v4/rootcacrl"
const nodeVolume = "dcstorage"
const pccsVolume = "dcpccs"
const teeReportServerVolume = "teereportserver"
const daemonFilepath = "/opt/dcnetio/data/.dcupgradedaemon"
const runCmdStateFilepath = "/opt/dcnetio/data/.cmdstate" //Record the status of currently running commands

const serverhost = "127.0.0.1"

const chainDataDir = "/opt/dcnetio/chaindata"

func ShowHelp() {

	fmt.Println("dcmanager version ", config.GetVersion, "EPC Size: ", util.GetEpcSize())
	fmt.Println("usage:  dc command [options]")
	fmt.Println("commands:")
	fmt.Println(" config                                  start config chainmode")
	fmt.Println(" start {storage|badger|chain|pccs|all}   start service with service_name")
	fmt.Println("                                         \"storage\": start dcstorage service")
	fmt.Println("                                         \"badger\": start Badger Service")
	fmt.Println("                                         \"chain\": start dcchain service")
	fmt.Println("                                         \"pccs\": start local pccs service")
	fmt.Println("                                         \"all\": start dcstorage and dcchain service")
	fmt.Println(" stop {storage|badger|chain|pccs|all}    stop service with service_name")
	fmt.Println("                                         \"storage\": stop dcstorage service")
	fmt.Println("                                         \"badger\": stop dcstorage, then Badger Service")
	fmt.Println("                                         \"chain\": stop dcchain service")
	fmt.Println("                                         \"pccs\": stop local pccs service")
	fmt.Println("                                         \"all\": stop dcstorage and dcchain service")
	fmt.Println(" status {storage|badger|chain|pccs|all}  check dc daemon status and service status")
	fmt.Println("                                         \"storage\": check dcstorage service status")
	fmt.Println("                                         \"badger\": check Badger Service status")
	fmt.Println("                                         \"chain\": check dcchain service status")
	fmt.Println("                                         \"pccs\": check local pccs service status")
	fmt.Println("                                         \"all\": check dcstorage and dcchain service status")
	fmt.Println(" log {storage|badger|chain|upgrade|pccs} [num] show service logs")
	fmt.Println("                                         \"storage\":  show dcstorage container running log")
	fmt.Println("                                         \"badger\": show Badger Service container log")
	fmt.Println("                                         \"chain\":  show dcchain container running log")
	fmt.Println("                                         \"upgrade\":  show dcupgrade container running log")
	fmt.Println("                                         \"pccs\":  show local pccs  running log")
	fmt.Println(" uniqueid                                show soft version and sgx enclaveid ")
	fmt.Println(" peerinfo                                show local running peer info")
	fmt.Println(" memusage                                show memory usage of local running peer")
	fmt.Println(" blockgc                                 send block gc command to dcsotrage")
	fmt.Println(" checksum  filepath                      generate  sha256 checksum for file in the \"filepath\"")
	fmt.Println(" get cid [--name][--timeout][--secret]   get file from dc net with \"cid\" ")
	fmt.Println("                                         \"--name\": file to save name")
	fmt.Println("                                         \"--timeout\":  wait seconds for file to complete download")
	fmt.Println("                                         \"--secret\":  file decode secret with base32 encoded")
	fmt.Println(" pccs_api_key [apikey]                   get or set pccs api key,if no apikey set,will show current apikey")
	fmt.Println(" rotate-keys                             generate new storage session keys")
}

var log = logging.Logger("dcmanager")

func ConfigCommandDeal() {
	//Determine whether it has been configured
	if config.RunningConfig.ValidatorFlag != "" {
		fmt.Print("chainmode is already configed,continue will clean the chain data,continue?(y/n): ")
		var input string
		for {
			input = ""
			fmt.Scanln(&input)
			input = strings.ToLower(input)
			if input != "y" && input != "n" {
				fmt.Print("please input y or n : ")
				continue
			} else {
				break
			}
		}
		if input == "y" {
			//remove dcchain docker
			err := removeDockerContainer(chainContainerName)
			if err != nil {
				log.Error(err)
				return
			}
			//Remove dcchain data directory
			err = os.RemoveAll(chainDataDir)
			if err != nil {
				log.Error(err)
				return
			}
		} else {
			return
		}

	}
	// Officially start configuring chainmode, prompting the user whether to use the current node as a verification node.
	fmt.Print("do you want to config this node as validator node?(y/n): ")
	var input string
	for {
		input = ""
		fmt.Scanln(&input)
		input = strings.ToLower(input)
		if input != "y" && input != "n" {
			fmt.Print("please input y or n : ")
			continue
		} else {
			break
		}
	}
	if input == "y" {
		config.RunningConfig.ValidatorFlag = "enable"
		config.RunningConfig.ChainSyncMode = "full"
	} else {
		config.RunningConfig.ValidatorFlag = "disable"
	}
	//Determine whether pccsapikey has been configured
	if config.RunningConfig.PccsKey == "" {
		fmt.Print("please input pccs api key: ")
		var input string
		for {
			input = ""
			fmt.Scanln(&input)
			if input == "" {
				fmt.Print("please input pccs api key: ")
				continue
			} else {
				break
			}
		}
		config.RunningConfig.PccsKey = input
	}
	//Save configuration
	if err := config.SaveConfig(config.RunningConfig); err != nil {
		fmt.Fprintf(os.Stdout, "save config fail,err: %v\n", err)
		return
	}
	// Prompt that the configuration is complete and automatically start dcchain
	fmt.Println("config chainmode success,starting dcchain service")
	err := startDcChain()
	if err == nil {
		showContainerLog(chainContainerName, 100)
	} else {
		log.Error(err)
	}
}

func StartCommandDeal() {
	if len(os.Args) < 3 {
		ShowHelp()
		return
	}
	switch os.Args[2] {
	case "storage":
		err := storageLifecycle("start", startDcStorageNodeLocked)
		if err == nil {
			showContainerLog(nodeContainerName, 100)
		} else {
			log.Error(err)
		}

	case "badger":
		if !config.RunningConfig.BadgerServiceEnabled {
			log.Error("Badger Service is disabled; enable it in both manage_config.yaml and dcstorage_config.yaml first")
			return
		}
		err := withLifecycleLock(lifecycleLockPath, func() error {
			if err := startBadgerServiceInDocker(); err != nil {
				return err
			}
			return reconcileBadgerServiceInstanceLocked()
		})
		if err == nil {
			showContainerLog(badgerServiceContainerName, 100)
		} else {
			log.Error(err)
		}

	case "chain":
		err := withLifecycleLock(lifecycleLockPath, startDcChain)
		if err == nil {
			showContainerLog(chainContainerName, 100)
		}
	case "pccs":
		err := withLifecycleLock(lifecycleLockPath, runPccsInDocker)
		if err == nil {
			showContainerLog(pccsContainerName, 100)
		}

	case "all":
		err := storageLifecycle("start", func() error {
			if err := startDcChain(); err != nil {
				return err
			}
			return startDcStorageNodeLocked()
		})
		if err == nil {
			showContainerLog(nodeContainerName, 100)
		} else {
			log.Error(err)
		}

	default:
		ShowHelp()
	}

}

func StopCommandDeal() {
	if len(os.Args) < 3 {
		ShowHelp()
		return
	}
	switch os.Args[2] {
	case "storage":
		if err := storageLifecycle("stop", stopStorageLocked); err != nil {
			log.Error(err)
		}
	case "badger":
		// A running dcstorage must never be left with its persistence service
		// intentionally stopped underneath it.
		if err := stopStorageAndBadger(); err != nil {
			log.Error(err)
		}
	case "chain":
		if err := withLifecycleLock(lifecycleLockPath, func() error {
			return util.StopContainer(context.Background(), chainContainerName, 60)
		}); err != nil {
			log.Error(err)
		}
	case "pccs":
		if err := withLifecycleLock(lifecycleLockPath, func() error {
			return util.StopContainer(context.Background(), pccsContainerName, 10)
		}); err != nil {
			log.Error(err)
		}
	case "all":
		if err := storageLifecycle("stop", func() error {
			if err := stopStorageAndBadgerLocked(); err != nil {
				return err
			}
			if err := util.StopContainer(context.Background(), chainContainerName, 60); err != nil {
				return err
			}
			return util.StopContainer(context.Background(), pccsContainerName, 10)
		}); err != nil {
			log.Error(err)
		}
	default:
		ShowHelp()
	}
}

func stopStorageLocked() error {
	if err := stopDcnodeInDocker(); err != nil {
		return fmt.Errorf("stop dcstorage: %w", err)
	}
	return stopUpgradeInDocker()
}

func stopStorageAndBadger() error {
	return storageLifecycle("stop", stopStorageAndBadgerLocked)
}

func stopStorageAndBadgerLocked() error {
	if err := stopStorageAndBadgerWith(func() error { return nil }, stopDcnodeInDocker, stopBadgerServiceInDocker); err != nil {
		return err
	}
	return stopUpgradeInDocker()
}

func stopStorageAndBadgerWith(writeDesiredState, stopNode, stopBadger func() error) error {
	if err := writeDesiredState(); err != nil {
		return fmt.Errorf("write dcstorage desired state: %w", err)
	}
	if err := stopNode(); err != nil {
		return fmt.Errorf("stop dcstorage: %w", err)
	}
	if err := stopBadger(); err != nil {
		return fmt.Errorf("stop Badger Service: %w", err)
	}
	return nil
}

// Get the running status of the program
func StatusCommandDeal() {
	if len(os.Args) < 2 {
		ShowHelp()
		return
	}
	secondArgs := "all"
	if len(os.Args) > 2 {
		secondArgs = os.Args[2]
	}
	dcStatus, _ := checkDcDeamonStatusDc()
	fmt.Println("daemon status:", statusToString(dcStatus))
	switch secondArgs {
	case "storage":
		nodeStatus, _ := checkDcnodeStatus()
		fmt.Println("dcstorage status:", statusToString(nodeStatus))
	case "badger":
		printBadgerStatus()
	case "chain":
		chainStatus, _ := checkDcchainStatus()
		fmt.Println("dcchain status:", statusToString(chainStatus))
	case "pccs":
		pccsStatus, _ := checkPccsStatus()
		fmt.Println("pccs status:", statusToString(pccsStatus))
	case "all":
		nodeStatus, _ := checkDcnodeStatus()
		fmt.Println("dcstorage status:", statusToString(nodeStatus))
		printBadgerStatus()
		chainStatus, _ := checkDcchainStatus()
		fmt.Println("dcchain status:", statusToString(chainStatus))
		pccsStatus, _ := checkPccsStatus()
		fmt.Println("pccs status:", statusToString(pccsStatus))
	default:
		ShowHelp()
	}
}

func printBadgerStatus() {
	running, err := checkBadgerServiceStatus()
	if err != nil {
		fmt.Printf("badger-service status: unknown (%v)\n", err)
		return
	}
	fmt.Println("badger-service status:", statusToString(running))
}

func statusToString(status bool) string {
	if status {
		return "running"
	} else {
		return "stopped"
	}
}

// Print the real-time running log of a specific program
func LogCommandDeal() { //
	if len(os.Args) < 3 {
		ShowHelp()
		return
	}
	tnum := 100
	if len(os.Args) > 3 {
		tnum, _ = strconv.Atoi(os.Args[3])
	}
	switch os.Args[2] {
	case "storage":
		showContainerLog(nodeContainerName, tnum)
	case "badger":
		showContainerLog(badgerServiceContainerName, tnum)
	case "chain":
		showContainerLog(chainContainerName, tnum)
	case "upgrade":
		showContainerLog(upgradeContainerName, tnum)
	case "pccs":
		showContainerLog(pccsContainerName, tnum)
	default:
		ShowHelp()
	}
}

// Upgrade command processing
func UpgradeCommandDeal() {
	if len(os.Args) > 2 {
		if os.Args[2] == "daemon" { //Enter daemon mode, automatically download and update dcstorage, and set it to boot and restart.
			//Determine whether the daemon has been started
			flag, _ := checkDcDeamonStatusDc()
			if flag && !daemonOwnsPID(daemonFilepath) {
				log.Info("daemon is already running")
				return
			}
			//fork new process to run in deamon mode
			if os.Getppid() != 1 {
				// Convert the execution file path in the command line parameters into a usable path
				cmd := exec.Command(os.Args[0], "upgrade", "daemon")
				cmd.SysProcAttr = &syscall.SysProcAttr{
					Setpgid: true,
					Pgid:    0,
				}
				cmd.Start() // Start executing a new process without waiting for the new process to exit
				os.Exit(0)
			} else {
				daemonCommandDeal()
			}
		} else {
			ShowHelp()
		}
	}
}

// 获取指定enclave的enclaveid
func UniqueIdCommandDeal() {
	if len(os.Args) < 2 {
		ShowHelp()
		return
	}
	fmtStr := "dcstorage version: %s,enclaveid: %s\ndcupgrade version: %s,enclaveid: %s\n"
	fmtStrStorage := "dcstorage version: %s,enclaveid: %s\n"
	upgradeVersion := ""
	upgradeEnclaveId := ""
	//Get the version and enclaveid information of dcupgrade
	//Determine whether dcupgrade is running
	upgradeStatus, _ := checkDcDeamonStatusDc()
	if upgradeStatus {
		var err error
		upgradeVersion, upgradeEnclaveId, err = getVersionByHttpGet(dcUpgradeListenPort)
		if err != nil {
			log.Error(err)
		}
	}
	storageVersion := ""
	storageEnclaveId := ""
	//Get dcstorage version and enclaveid information
	//Determine whether dcstorage is running
	nodeStatus, _ := checkDcnodeStatus()
	if nodeStatus {
		var err error
		storageVersion, storageEnclaveId, err = getVersionByHttpGet(dcStorageListenPort)
		if err != nil {
			log.Error(err)
		}
	}
	fmt.Println("dcmanager version ", config.GetVersion)
	if upgradeVersion != "" {
		fmt.Printf(fmtStr, storageVersion, storageEnclaveId, upgradeVersion, upgradeEnclaveId)
	} else {
		fmt.Printf(fmtStrStorage, storageVersion, storageEnclaveId)
	}
}

// Get node information running locally
func PeerInfoCommandDeal() {
	peerid, pubkey, walletAddr, err := getPeerInfoByHttpGet()
	if err != nil {
		fmt.Println("get peerinfo failed,please make sure storage service is running")
		return
	}
	_, account, err := mbase.Decode(pubkey)
	if err != nil {
		fmt.Println("decode pubkey failed")
	}
	hexAccount := codec.HexEncodeToString(account)
	fmt.Printf("peer ID: %s\npeer Pubkey: %s\npeer Account: %s\npeer Wallet Address: %s\n", peerid, pubkey, hexAccount, walletAddr)
}

// Get the current memory usage of the node running locally
func MemoryUsageCommandDeal() {
	memUsageInfo, err := getMemoryUsageByHttpGet()
	if err != nil {
		fmt.Println("get memory usage failed,please make sure storage service is running")
		return
	}
	fmt.Printf("dcstorage memory usage: %s\n", memUsageInfo)
}

// Manually start the block recycling command of dcstorage
func BlockGcCommandDeal() {
	err := sendBlockGcCommand()
	if err != nil {
		fmt.Println("block gc command deal failed,please make sure storage service is running")
		return
	}
	fmt.Println("dcstorage gc command has been sent")
}

// Generate hash check code of file
func ChecksumCommandDeal() {
	if len(os.Args) < 3 {
		fmt.Println("Usage: dc checksum <file>")
		os.Exit(1)
	}
	for _, filename := range os.Args[2:] {
		checksum, err := util.Sha256sum(filename)
		if err != nil {
			fmt.Fprintf(os.Stderr, "checksum: %v\n", err)
			continue
		}
		fmt.Printf("%s\t%s\n", checksum, filename)
	}
}

// Download files from dc network
func GetFileFromIpfsCommandDeal() {
	if len(os.Args) < 3 {
		ShowHelp()
		return
	}
	cid := os.Args[2]

	ipfsCmd := flag.NewFlagSet("ipfs", flag.ExitOnError)
	name := ipfsCmd.String("name", cid, "")
	timeout := ipfsCmd.Int("timeout", 600, "")
	secret := ipfsCmd.String("secret", "", "")
	if len(os.Args) > 3 {
		ipfsCmd.Parse(os.Args[3:])
	}
	tTimeout := time.Duration(*timeout) * time.Second
	//Query the node where the file exists from the blockchain based on cid
	fileSize, addrInfos, err := blockchain.GetPeerAddrsForCid(cid)
	if err != nil || len(addrInfos) == 0 {
		fmt.Fprintf(os.Stderr, "Failed to get file with cid:%s ,err:%v\n", cid, err)
		return
	}
	tObj := &util.TransmitObj{
		TotalSize: uint64(fileSize),
		LogFlag:   false,
	}
	fmt.Println("get storage location information success")
	util.DownloadFromIpfs(cid, *secret, *name, addrInfos, tTimeout, tObj)
}

type SessionKeyRes struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Result  string `json:"result"`
}

func RotateKeyCommandDeal() (sessionKey string, err error) {
	//check dcchain status
	status, err := checkDcchainStatus()
	if err != nil {
		fmt.Println("dcchain is not running")
		return "", err
	}
	if !status {
		fmt.Println("dcchain is not running")
		return "", errors.New("dcchain is not running")
	}
	if config.RunningConfig.ValidatorFlag != "enable" {
		fmt.Println("current node isn't configed as validator, please config node as validator by running command \" dc config\" first")
		return "", errors.New("only validator can rotate key")
	}
	//make http request to dcchain
	chainRpcUrl := fmt.Sprintf("http://%s:%d", serverhost, config.RunningConfig.ChainRpcListenPort)
	postData := `{"id":1, "jsonrpc":"2.0", "method": "author_rotateKeys", "params":[]}`
	res, err := util.HttpPost(chainRpcUrl, []byte(postData))
	if err != nil {
		fmt.Fprintf(os.Stderr, "request author_rotateKeys fail,  err: %v\n", err)
		return
	}
	var sessionKeyRes SessionKeyRes
	err = json.Unmarshal(res, &sessionKeyRes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse res author_rotateKeys failed,  err: %v\n", err)
		return
	}
	sessionKey = sessionKeyRes.Result
	fmt.Fprintf(os.Stdout, "session key: %s\n", sessionKey)
	return
}

// Setting or display of pccs apikey
func PccsApiKeyCommandDeal() {
	if len(os.Args) >= 3 { //Need to set pccsapikey
		apiKey := os.Args[2]
		config.RunningConfig.PccsKey = apiKey
		if err := config.SaveConfig(config.RunningConfig); err != nil {
			fmt.Fprintf(os.Stdout, "save config fail,err: %v\n", err)
			return
		}
		fmt.Fprintf(os.Stdout, "set api key success\n")
	} else {
		fmt.Fprintf(os.Stdout, "pccs apikey: %s\n", config.RunningConfig.PccsKey)
	}
}

// Get the running status of dcstorage
func checkDcnodeStatus() (bool, error) {
	return checkContainerRunning(nodeContainerName)
}

// Get the running status of dcchain
func checkDcchainStatus() (bool, error) {
	return checkContainerRunning(chainContainerName)
}

// Get the running status of dcmanager
func checkDcDeamonStatusDc() (status bool, err error) {
	// Look for the dcmanager process.
	status = false
	//read content from .dcdaemon
	content, err := os.ReadFile(daemonFilepath)
	if err != nil {
		return
	}
	//get pid from .dcdaemon
	pid, err := strconv.Atoi(string(content))
	if err != nil {
		log.Errorf("get pid from %s  error:%v", daemonFilepath, err)
		return
	}
	//check if the pid is running
	p, err := ps.FindProcess(pid)
	if err != nil || p == nil {
		return
	}
	status = true
	return
}

// Get the command status of dcnode. The background service will automatically start dcnode only when dcnode is running.
func checkDcnodeCmdState() bool {
	started, err := storageStartRequested(runCmdStateFilepath)
	return err == nil && started
}

func storageStartRequested(path string) (bool, error) {
	state, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return string(state) == "start", err
}

// Set the command status of dcnode
func setDcnodeCmdState(state string) (err error) {
	err = os.WriteFile(runCmdStateFilepath, []byte(state), 0644)
	if err != nil {
		log.Errorf("write .cmdstate file error:%v\n", err)
		return
	}
	return
}

// Get the running status of pccs
func checkPccsStatus() (bool, error) {
	return checkContainerRunning(pccsContainerName)
}

func daemonOwnsPID(path string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && string(raw) == strconv.Itoa(os.Getpid())
}

func execCurrentProcess(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, append([]string{exe}, args...), os.Environ())
}

func claimDaemonPID(path string) error {
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(content) > 0 {
		pid, err := strconv.Atoi(string(content))
		if err != nil {
			return fmt.Errorf("invalid daemon PID: %w", err)
		}
		if pid == os.Getpid() {
			return nil
		}
		p, err := ps.FindProcess(pid)
		if err != nil {
			return err
		}
		if p != nil {
			return fmt.Errorf("daemon already running (PID %d)", pid)
		}
	}
	return os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0644)
}

func daemonCommandDeal() {
	// Serialize PID claims across concurrent launches. A re-exec retains its PID.
	if err := withLifecycleLock(lifecycleLockPath, func() error { return claimDaemonPID(daemonFilepath) }); err != nil {
		log.Errorf("claim dcmanager daemon PID: %v", err)
		return
	}
	// Start upgrade and persistence dependency supervision.
	upgradeTicker := time.NewTicker(time.Minute * 5)
	dependencyTicker := time.NewTicker(10 * time.Second)
	defer upgradeTicker.Stop()
	defer dependencyTicker.Stop()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(quit)
	runDaemonChecks(runCmdStateFilepath, upgradeTicker.C, dependencyTicker.C, quit, upgradeDeal, reconcileBadgerServiceInstance)
	os.Remove(daemonFilepath)
	os.Exit(1)
}

func runDaemonChecks(statePath string, upgradeTicks, dependencyTicks <-chan time.Time, quit <-chan os.Signal,
	upgrade func(string, *versionFailureState, bool) error, reconcile func() error,
) {
	worker := newUpgradeWorker()
	worker.cooldownLimit = func() time.Duration {
		if !storageUsesTEE() {
			return 0
		}
		return onlineCooldownLimit(blockchain.GetOnchainPeerNumber)
	}
	check := func(startup bool) {
		now := time.Now()
		if worker.running {
			return
		}
		started, err := storageStartRequested(statePath)
		if err != nil {
			log.Errorf("read dcstorage desired state: %v", err)
			return
		}
		if !started {
			log.Info("skip dcstorage upgrade check: no storage start requested")
			return
		}
		revision, err := readStorageRevision(statePath)
		if err != nil {
			log.Errorf("capture upgrade intent: %v", err)
			return
		}
		worker.start(now, revision, func() error {
			log.Infof("dcstorage upgrade check started startup=%t", startup)
			return upgrade(revision, &worker.versionFailure, startup)
		})
	}

	// The daemon has loaded manage_config.yaml and registered its signal handler.
	// Submit the first check before waiting for the five-minute ticker.
	check(true)
	for {
		select {
		case <-dependencyTicks:
			if err := reconcile(); err != nil {
				log.Errorf("reconcile Badger Service dependency failed: %v", err)
			}
		case <-upgradeTicks:
			check(false)
		case result := <-worker.results:
			worker.running = false
			var pause *recoveryPause
			if errors.As(result.err, &pause) {
				worker.cooldownRevision = result.revision
				worker.nextUpgradeAt = pause.until
				log.Infof("resuming automatic upgrade cooldown until %s", pause.until)
				continue
			}
			if errors.Is(result.err, errDrainRecovered) {
				// Do not put a freshly recovered node back into drain on the next tick.
				worker.cooldownRevision = result.revision
				worker.nextUpgradeAt = time.Now().Add(recoveryCooldown)
				log.Warnf("dcstorage recovered; automatic upgrade paused for one hour: %v", result.err)
				continue
			}
			if result.err != nil && result.err != errUpgradeRestart {
				log.Errorf("dcstorage upgrade check failed: %v", result.err)
				continue
			}
			if err := upgradeTransition(result.revision, func() error {
				if result.cooldownMax > 0 {
					delay := randomCooldown(result.cooldownMax, rand.Int63n)
					worker.cooldownRevision = result.revision
					worker.nextUpgradeAt = time.Now().Add(delay)
					log.Infof("dcstorage upgrade cooldown=%s maximum=%s, next check eligible at %s", delay, result.cooldownMax, worker.nextUpgradeAt)
				}
				if result.err == errUpgradeRestart {
					// Replace this process in place. A fork races the old PID file and
					// systemd may kill the child when the main process exits.
					return execCurrentProcess("upgrade", "daemon")
				}
				return nil
			}); err != nil {
				log.Warnf("could not apply dcstorage upgrade result: %v", err)
			}
		case <-quit:
			return
		}
	}
}

func onlineCooldownLimit(read func(context.Context) (uint32, error)) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	online, err := read(ctx)
	if err != nil {
		log.Warnf("get online node count for upgrade cooldown failed: %v, using 24h maximum", err)
		return 24 * time.Hour
	}
	log.Infof("dcstorage upgrade check online nodes=%d", online)
	return upgradeCooldownMaximum(online)
}

func upgradeCooldownMaximum(online uint32) time.Duration {
	switch {
	case online <= 20:
		return time.Hour
	case online <= 100:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func randomCooldown(max time.Duration, sample func(int64) int64) time.Duration {
	return time.Duration(sample(int64(max/time.Second))) * time.Second
}

func startDcStorageNodeLocked() error {
	if err := prepareStorageDependenciesLocked(); err != nil {
		return err
	}
	if err := startBadgerServiceInDocker(); err != nil {
		return fmt.Errorf("start Badger Service dependency: %w", err)
	}
	if err := stopDcstorageIfBadgerInstanceChanged(); err != nil {
		return fmt.Errorf("prepare dcstorage for Badger Service session: %w", err)
	}
	return startPreparedStorageLocked(runningNodeImage())
}

func validateStorageStartup() error {
	if _, err := readDcstorageBadgerConfig(); err != nil {
		return fmt.Errorf("validate Badger Service configuration: %w", err)
	}
	return validateStorageHostModeWith(config.RunningConfig.BadgerServiceEnabled, config.RunningConfig.BadgerServiceMode, util.IsSgx2Support())
}

// Shared with upgrades. This must never stop dcstorage or switch its datastore.
func prepareStorageDependenciesLocked() error {
	if err := validateStorageStartup(); err != nil {
		return err
	}
	if _, err := util.CreateVolume(context.Background(), nodeVolume); err != nil {
		return err
	}
	if err := runPccsInDocker(); err != nil {
		return err
	}
	if needsStorageReportAgentWith(config.RunningConfig.TeeReportServerImage, util.IsSgx2Support()) {
		if err := startTeeReportServerDocker(); err != nil {
			return fmt.Errorf("start legacy dcstorage report agent: %w", err)
		}
	}
	return nil
}

// After a drain, only launch the node and establish its Badger session.
func startPreparedStorageLocked(nodeImage string) error {
	if config.RunningConfig.BadgerServiceEnabled {
		return startDcnodeWithStableBadgerInstance(badgerServiceInstance, func() error {
			return startDcnodeInDockerWithImage(nodeImage)
		}, stopDcnodeInDocker, recordBadgerServiceInstance)
	}
	return startDcnodeInDockerWithImage(nodeImage)
}

func startDcChain() error {

	return startDcchainInDocker()
}

func startDcnodeInDockerWithImage(nodeImage string) (err error) {
	ctx := context.Background()
	logConfig := container.LogConfig{
		Type: "json-file",
		Config: map[string]string{
			"max-size": "100m",
			"max-file": "3",
		},
	}
	dataMount := mount.Mount{
		Type:   mount.TypeVolume,
		Source: nodeVolume,
		Target: "/opt/dcnetio/data",
	}
	disksMount := mount.Mount{
		Type:        mount.TypeBind,
		Source:      "/opt/dcnetio/disks",
		Target:      "/opt/dcnetio/disks",
		Consistency: mount.ConsistencyDefault,
		BindOptions: &mount.BindOptions{
			Propagation: mount.PropagationShared,
		},
	}
	etcMount := mount.Mount{
		Type:   mount.TypeBind,
		Source: "/opt/dcnetio/etc",
		Target: "/opt/dcnetio/etc",
	}
	mounts := []mount.Mount{dataMount, disksMount, etcMount}
	if config.RunningConfig.BadgerServiceEnabled {
		mounts = append(mounts, mount.Mount{
			Type:   mount.TypeBind,
			Source: badgerServiceRunDir,
			Target: badgerServiceRunDir,
		})
	}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{
			Name: "unless-stopped",
		},
		Mounts:      mounts,
		NetworkMode: "host",
		Resources: container.Resources{
			Devices: []container.DeviceMapping{
				{
					PathOnHost:        "/dev/sgx/enclave",
					PathInContainer:   "/dev/sgx/enclave",
					CgroupPermissions: "rwm",
				},
				{
					PathOnHost:        "/dev/sgx/provision",
					PathInContainer:   "/dev/sgx/provision",
					CgroupPermissions: "rwm",
				},
			},
		},
		LogConfig: logConfig,
	}
	nativeMode := nativeStorageNodeWith(config.RunningConfig.BadgerServiceEnabled, config.RunningConfig.BadgerServiceMode, util.IsSgx2Support())
	// Native mode never receives SGX devices, even on a host that happens to support SGX2.
	if nativeMode || !util.IsSgxSupport() {
		hostConfig = &container.HostConfig{
			RestartPolicy: container.RestartPolicy{
				Name: "unless-stopped",
			},
			Mounts:      mounts,
			NetworkMode: "host",
			LogConfig:   logConfig,
		}
	}
	containerConfig := &container.Config{ //Native dcstorage is selected explicitly by BadgerServiceMode.
		Image:      nodeImage,
		Entrypoint: []string{"dcstorage_native"},
	}
	//Determine whether sgx2 is supported
	if util.IsSgx2Support() && !nativeMode {
		containerConfig = &container.Config{
			Image:      nodeImage,
			Entrypoint: []string{"dcstorage"},
		}
	}

	// Keep automatic replacement disabled for dcstorage. On drift, operators must
	// stop the service and recreate it so remote storage is never restarted here.
	err = util.StartContainer(ctx, nodeContainerName, false, containerConfig, hostConfig)
	if err != nil {
		conflictMsg := fmt.Sprintf("Conflict. The container name \"/%s\" is already in use by container", nodeContainerName)
		if strings.Contains(err.Error(), conflictMsg) {
			err = fmt.Errorf("container %s already exist,please manual remove it first", nodeContainerName)
		}
	}
	return
}

// start dcchain in docker
func startDcchainInDocker() (err error) {
	ctx := context.Background()
	logConfig := container.LogConfig{
		Type: "json-file",
		Config: map[string]string{
			"max-size": "100m",
			"max-file": "3",
		},
	}

	_, err = os.Stat(chainDataDir)
	if err != nil {
		if os.IsNotExist(err) { //file does not exist
			//Create a directory
			err = os.MkdirAll(chainDataDir, os.ModePerm)
			if err != nil {
				return
			}
		} else {
			return
		}
	}
	dataMount := mount.Mount{
		Type:        mount.TypeBind,
		Source:      chainDataDir,
		Target:      chainDataDir,
		Consistency: mount.ConsistencyDefault,
		BindOptions: &mount.BindOptions{
			Propagation: mount.PropagationShared,
		},
	}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{
			Name: "always",
		},
		Mounts:      []mount.Mount{dataMount},
		NetworkMode: "host",
		LogConfig:   logConfig,
	}
	var entrypoint []string
	entrypoint = append(entrypoint, "dcchain")
	entrypoint = append(entrypoint, "--chain=mainnet")
	entrypoint = append(entrypoint, "--port")
	entrypoint = append(entrypoint, "60666")
	if len(config.RunningConfig.ChainBootNode) > 20 {
		entrypoint = append(entrypoint, "--bootnodes")
		entrypoint = append(entrypoint, config.RunningConfig.ChainBootNode)
	}
	if config.RunningConfig.ValidatorFlag == "enable" {
		entrypoint = append(entrypoint, "--state-pruning")
		entrypoint = append(entrypoint, "archive")
		entrypoint = append(entrypoint, "--blocks-pruning")
		entrypoint = append(entrypoint, "archive")
		entrypoint = append(entrypoint, "--validator")
		fmt.Println("start dcchain with validator mode")
	}
	if config.RunningConfig.ChainExposeFlag == "enable" {
		entrypoint = append(entrypoint, "--unsafe-rpc-external")
		entrypoint = append(entrypoint, "--rpc-cors")
		entrypoint = append(entrypoint, "all")
	}

	entrypoint = append(entrypoint, "-d")
	entrypoint = append(entrypoint, chainDataDir)
	entrypoint = append(entrypoint, "--sync")
	if config.RunningConfig.ChainSyncMode != "" {
		entrypoint = append(entrypoint, config.RunningConfig.ChainSyncMode)
	} else {
		entrypoint = append(entrypoint, "full")
	}
	entrypoint = append(entrypoint, "--pool-limit")
	entrypoint = append(entrypoint, "819200")
	entrypoint = append(entrypoint, "--pool-kbytes")
	entrypoint = append(entrypoint, "2048000")
	entrypoint = append(entrypoint, "--rpc-max-subscriptions-per-connection")
	entrypoint = append(entrypoint, "1024000")
	entrypoint = append(entrypoint, "--name")
	entrypoint = append(entrypoint, config.RunningConfig.ChainNodeName)

	containerConfig := &container.Config{
		Image:      config.RunningConfig.ChainImage,
		Entrypoint: entrypoint,
	}
	//start container
	err = util.StartContainer(ctx, chainContainerName, true, containerConfig, hostConfig)
	return

}

// start dcupgrade in docker
func startDcupgradeInDocker() (err error) {
	ctx := context.Background()
	logConfig := container.LogConfig{
		Type: "json-file",
		Config: map[string]string{
			"max-size": "10m",
			"max-file": "3",
		},
	}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{
			Name: "always",
		},
		NetworkMode: "host",
		Resources: container.Resources{
			Devices: []container.DeviceMapping{
				{
					PathOnHost:        "/dev/sgx/enclave",
					PathInContainer:   "/dev/sgx/enclave",
					CgroupPermissions: "rwm",
				},
				{
					PathOnHost:        "/dev/sgx/provision",
					PathInContainer:   "/dev/sgx/provision",
					CgroupPermissions: "rwm",
				},
			},
		},
		LogConfig: logConfig,
	}
	containerConfig := &container.Config{
		Image: config.RunningConfig.UpgradeImage,
	}
	//start container
	err = util.StartContainer(ctx, upgradeContainerName, true, containerConfig, hostConfig)
	return
}

// start teeReportServer in docker
func startTeeReportServerDocker() (err error) {
	ctx := context.Background()
	_, err = util.CreateVolume(ctx, teeReportServerVolume)
	if err != nil {
		return
	}
	logConfig := container.LogConfig{
		Type: "json-file",
		Config: map[string]string{
			"max-size": "10m",
			"max-file": "3",
		},
	}
	dataMount := mount.Mount{
		Type:   mount.TypeVolume,
		Source: teeReportServerVolume,
		Target: "/opt/dcnetio/dcteereportserver",
	}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{
			Name: "always",
		},
		NetworkMode: "host",
		Mounts:      []mount.Mount{dataMount},
		Resources: container.Resources{
			Devices: []container.DeviceMapping{
				{
					PathOnHost:        "/dev/sgx/enclave",
					PathInContainer:   "/dev/sgx/enclave",
					CgroupPermissions: "rwm",
				},
				{
					PathOnHost:        "/dev/sgx/provision",
					PathInContainer:   "/dev/sgx/provision",
					CgroupPermissions: "rwm",
				},
			},
		},
		LogConfig: logConfig,
	}
	containerConfig := &container.Config{
		Image:      config.RunningConfig.TeeReportServerImage,
		Entrypoint: []string{"dcteereportserver"},
	}
	//start container
	err = util.StartContainer(ctx, teeReportServerContainerName, true, containerConfig, hostConfig)
	return
}

// stopDcnodeInDocker stop dcstorage in docker
func stopDcnodeInDocker() (err error) {
	ctx := context.Background()
	err = util.StopContainer(ctx, nodeContainerName, 60)
	return
}

// stop dcupgrade in docker
func stopUpgradeInDocker() error {
	return util.StopContainer(context.Background(), upgradeContainerName, 10)
}

// stop dcchain in docker
func stopDcchainInDocker() {
	ctx := context.Background()
	util.StopContainer(ctx, chainContainerName, 60)
}

// stop dcpccs in docker
func stopPccsInDocker() {
	ctx := context.Background()
	util.StopContainer(ctx, pccsContainerName, 10)

}

// remove container from docker by container name
func removeDockerContainer(containerName string) (err error) {
	ctx := context.Background()
	err = util.RemoveContainer(ctx, containerName)
	return
}

// Use the dcstorage and dcupdate programs to provide local random number query services and obtain their corresponding enclavid
func getVersionByHttpGet(localport int) (version string, enclaveId string, err error) {
	dcEnclaveIdUrl := fmt.Sprintf("http://%s:%d/version", serverhost, localport)
	respBody, err := util.HttpGet(dcEnclaveIdUrl)
	if err != nil {
		return
	}
	versionInfo := string(respBody)
	values := strings.Split(versionInfo, "@")
	if len(values) < 2 {
		err = fmt.Errorf("get invalid version info")
	} else {
		enclaveId = values[0]
		version = values[1]
	}
	return

}

// Use the dcstorage program to provide local random number query service and obtain node information
func getPeerInfoByHttpGet() (peerid, account, walletAddr string, err error) {
	dcPeerInfoUrl := fmt.Sprintf("http://%s:%d/peerinfo", serverhost, dcStorageListenPort)
	respBody, err := util.HttpGet(dcPeerInfoUrl)
	if err != nil {
		return
	}
	peerInfo := string(respBody)
	values := strings.Split(peerInfo, "@")
	if len(values) < 3 {
		log.Errorf("get invalid peer info")
	} else {
		peerid = values[0]
		account = values[1]
		walletAddr = values[2]
	}
	return

}

// Use the dcstorage program to provide query services and obtain memory usage information of node programs.
func getMemoryUsageByHttpGet() (memusage string, err error) {
	dcPeerInfoUrl := fmt.Sprintf("http://%s:%d/mem", serverhost, dcStorageListenPort)
	respBody, err := util.HttpGet(dcPeerInfoUrl)
	if err != nil {
		return
	}
	memusage = string(respBody)
	return

}

// Send gc command to dcstorage
func sendBlockGcCommand() (err error) {
	dcPeerInfoUrl := fmt.Sprintf("http://%s:%d/blockgc", serverhost, dcStorageListenPort)
	_, err = util.HttpGet(dcPeerInfoUrl)
	return
}

// During the upgrade process, wait for dcupdate to obtain the node key from dcstorage
func waitDcUpdateGetPeerSecret() (bool, error) {
	dcSecretFlagUrl := fmt.Sprintf("http://%s:%d/secretflag", serverhost, dcUpgradeListenPort)
	return waitForPeerSecret(time.Second, time.Minute, func() ([]byte, error) { return util.HttpGet(dcSecretFlagUrl) })
}

func waitForPeerSecret(interval, timeout time.Duration, get func() ([]byte, error)) (bool, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var lastErr error
	for {
		select {
		case <-deadline.C:
			if lastErr != nil {
				return false, fmt.Errorf("wait for peer secret: %w", lastErr)
			}
			return false, errors.New("peer secret timeout")
		case <-ticker.C:
			body, err := get()
			if err != nil {
				lastErr = err
				continue
			}
			if string(body) == "true" {
				return true, nil
			}
		}
	}
}

// During the upgrade process, wait for the new version of dcstorage to retrieve the key from dcupdate.
func waitNewDcGetPeerSecret() (bool, error) {
	dcSecretFlagUrl := fmt.Sprintf("http://%s:%d/upgradeflag", serverhost, dcUpgradeListenPort)
	return waitForPeerSecret(time.Second, 10*time.Minute, func() ([]byte, error) { return util.HttpGet(dcSecretFlagUrl) })
}

type versionFailureState struct {
	revision     string
	firstFailure time.Time
}

func (state *versionFailureState) record(now time.Time, revision string, failed bool) bool {
	if state.revision != revision {
		state.revision = revision
		state.firstFailure = time.Time{}
	}
	if !failed {
		state.firstFailure = time.Time{}
		return false
	}
	if state.firstFailure.IsZero() {
		state.firstFailure = now
		return false
	}
	if now.Sub(state.firstFailure) < 10*time.Minute {
		return false
	}
	state.firstFailure = time.Time{}
	return true
}

func ensureUpgradeDependencies(
	checkNode, checkPccs func() (bool, error),
	startNode, startPccs func() error,
) error {
	status, err := checkNode()
	if err != nil {
		return fmt.Errorf("check dcstorage status before upgrade: %w", err)
	}
	if !status {
		return startNode()
	}
	status, err = checkPccs()
	if err != nil {
		return fmt.Errorf("check pccs status before upgrade: %w", err)
	}
	if !status {
		return startPccs()
	}
	return nil
}

func selectUpgradeTarget(chain, configured *config.DcProgram, validEnclave func(string) (bool, error)) (*config.DcProgram, string, error) {
	recommended, err := goversion.NewVersion(chain.Version)
	if err != nil {
		return nil, "", fmt.Errorf("invalid blockchain version: %w", err)
	}
	if configured.Version != "" || configured.EnclaveId != "" {
		requested, parseErr := goversion.NewVersion(configured.Version)
		switch {
		case parseErr != nil || configured.EnclaveId == "":
			log.Warn("ignoring newVersion: require a valid version and enclaveId")
		case !recommended.LessThan(requested):
			log.Infof("using blockchain version %s because newVersion %s is not higher", recommended, requested)
		default:
			valid, err := validEnclave(configured.EnclaveId)
			if err != nil {
				return nil, "", fmt.Errorf("verify newVersion enclaveId: %w", err)
			}
			if valid {
				return configured, "newVersion", nil
			}
			log.Warnf("ignoring newVersion %s: could not verify enclaveId on chain", requested)
		}
	}
	return chain, "blockchain", nil
}

func retryStartupVersion(interval, timeout time.Duration, read func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		time.Sleep(interval)
		err := read()
		if err == nil || time.Until(deadline) < interval {
			return err
		}
	}
}

func verifyUpgradedStorage(version, enclaveID string, target *config.DcProgram, tee bool, stop func() error) error {
	if version != target.Version {
		return fmt.Errorf("dcstorage version mismatch: running=%s target=%s", version, target.Version)
	}
	if tee && enclaveID != target.EnclaveId {
		return errors.Join(errors.New("upgraded dcstorage enclaveId does not match target"), stop())
	}
	return nil
}

// dcstorage 程序升级处理
func upgradeDeal(revision string, versionFailure *versionFailureState, startup bool) (err error) {
	//Determine whether the current dcstorage is running, if not, start dcstorage
	err = upgradeTransition(revision, func() error {
		return ensureUpgradeDependencies(checkDcnodeStatus, checkPccsStatus, startDcStorageNodeLocked, runPccsInDocker)
	})
	if err != nil {
		return err
	}
	// A prior drain may have closed all business endpoints. Its recovery
	// cannot depend on image downloads, /version or blockchain availability.
	ticket, retryAfter, err := loadDrain(shutdownRecordPath, revision, time.Now())
	if err != nil {
		return err
	}
	if !retryAfter.IsZero() {
		return &recoveryPause{retryAfter}
	}
	if ticket.id != "" {
		return resumeStorageShutdown(revision, ticket)
	}
	//Get the version and enclaveid of the currently running dcstorage
	version, enclaveId, err := getVersionByHttpGet(dcStorageListenPort)
	if err != nil {
		needHelper := versionFailure.record(time.Now(), revision, true)
		if startup {
			// Only poll the read-only endpoint during cold start. Never repeat
			// container transitions or hold the lifecycle lock while waiting.
			log.Info("waiting for dcstorage /version, retrying every 10s for up to 2m")
			err = retryStartupVersion(10*time.Second, 2*time.Minute, func() error {
				version, enclaveId, err = getVersionByHttpGet(dcStorageListenPort)
				return err
			})
			if err == nil {
				// A stop or reconfiguration during startup invalidates this check.
				err = upgradeTransition(revision, func() error { return nil })
				if err != nil {
					return err
				}
			}
		}
		if err != nil {
			if needHelper && storageUsesTEE() {
				if helperErr := upgradeTransition(revision, startDcupgradeInDocker); helperErr != nil {
					return errors.Join(err, helperErr)
				}
			}
			return fmt.Errorf("read dcstorage version: %w", err)
		}
	}
	versionFailure.record(time.Now(), revision, false)
	log.Infof("dcstorage upgrade check current=%s configured=%s, checking blockchain", version, config.RunningConfig.NewVersion.Version)
	//Get the latest configured node enclaveid on the blockchain
	programInfo, err := blockchain.GetConfigedDcStorageInfo()
	if err != nil {
		log.Errorf("get dcstorage version info from blockchain fail,err: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	programInfo, source, err := selectUpgradeTarget(programInfo, &config.RunningConfig.NewVersion, func(id string) (bool, error) {
		return blockchain.CheckEnclaveID(ctx, id)
	})
	if err != nil {
		return err
	}
	log.Infof("dcstorage upgrade check current=%s target=%s source=%s", version, programInfo.Version, source)
	if storageUsesTEE() && enclaveId == programInfo.EnclaveId {
		log.Info("skip dcstorage upgrade: already running the target enclave")
		return nil
	}
	// A selected newVersion has already passed the same signature check.
	if source == "blockchain" {
		valid, err := blockchain.CheckEnclaveID(ctx, programInfo.EnclaveId)
		if err != nil {
			return fmt.Errorf("verify recommended enclaveId: %w", err)
		}
		if !valid {
			return fmt.Errorf("could not verify target enclaveId on chain for dcstorage %s", programInfo.Version)
		}
	}
	//Compare the old and new version numbers to determine whether an upgrade is needed
	localVersion, err := goversion.NewVersion(version)
	if err != nil {
		log.Errorf("invalid local version format,err: %v", err)
		return
	}
	configedVersion, err := goversion.NewVersion(programInfo.Version)
	if err != nil {
		log.Errorf("invalid new version format,err: %v", err)
		return
	}
	if !localVersion.LessThan(configedVersion) {
		log.Infof("skip dcstorage upgrade: current=%s target=%s", localVersion, configedVersion)
		return nil
	}
	log.Infof("preparing dcstorage upgrade current=%s target=%s source=%s", localVersion, configedVersion, source)
	previous := *config.RunningConfig
	previous.NodeImage = runningNodeImage()
	shutdown := localShutdownClient()
	defer shutdown.http.CloseIdleConnections()
	err = shutdown.installStorageUpgrade(version, programInfo, config.Config_file_path, previous, func(update *stagedImage) error {
		return prepareUpgradeServices(revision, update)
	}, func(update *stagedImage) error {
		return shutdown.stopForStorageUpgrade(version, revision, update)
	})
	if err != nil {
		return err
	}
	if storageUsesTEE() {
		log.Info("wait new version to get peer secret")
		// Wait for the new version of dcstorage to successfully obtain the node key
		_, err = waitNewDcGetPeerSecret()
		if err != nil {
			log.Errorf("update fail,err: %v", err)
			return
		}
		if err = upgradeTransition(revision, func() error {
			return util.StopContainer(context.Background(), upgradeContainerName, 10)
		}); err != nil {
			return err
		}
		log.Infof("new version dcstorage  get peer sceret success")
	}
	//Wait for dcstorage to restart successfully after obtaining the secret. Wait up to 10 minutes.
	log.Info("waiting for upgraded dcstorage /version")
	count := 0
	for {
		//Determine whether the new version of the program is running normally by checking the version
		version, enclaveId, err = getVersionByHttpGet(dcStorageListenPort)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Second)
		count++
		if count > 60 {
			log.Errorf("new version dcstorage start fail,err : %v", err)
			break
		}
	}
	if err != nil {
		return fmt.Errorf("read upgraded dcstorage version: %w", err)
	}
	if err := verifyUpgradedStorage(version, enclaveId, programInfo, storageUsesTEE(), func() error {
		return upgradeTransition(revision, stopDcnodeInDocker)
	}); err != nil {
		return err
	}
	if err := upgradeTransition(revision, func() error {
		log.Infof("dcstorage upgrade success,version: %s,enclaveid: %s", version, enclaveId)
		return nil
	}); err != nil {
		return err
	}
	//dc自身重启,因为启动docker容器的时候，内存会有泄漏，无法回收,所以重启后台升级服务
	return errUpgradeRestart
}

// Keep all downloads, configuration writes and key-transfer waits outside
// the shutdown handshake. A failed preparation never reaches replace.
func (s shutdownClient) installStorageUpgrade(version string, target *config.DcProgram, path string, previous config.DcManageConfig,
	prepare, replace func(*stagedImage) error,
) error {
	// A lost journal or a new start revision can hide an earlier shutdown.
	// Never spend its remaining watchdog budget on a new download.
	st, err := s.status(context.Background(), "")
	if err != nil && !(errors.Is(err, errLegacyShutdown) && legacyShutdownVersion(version)) {
		return fmt.Errorf("check dcstorage before image preparation: %w", err)
	}
	if err == nil && st.State != "running" {
		return fmt.Errorf("skip image preparation: dcstorage already in state %q", st.State)
	}
	image, err := prepareStorageImage(target, previous.Registry)
	if err != nil {
		return err
	}
	update, err := stageImage(path, previous, image)
	if err != nil {
		return fmt.Errorf("prepare storage image configuration: %w", err)
	}
	defer update.discard()
	if err := prepare(update); err != nil {
		return err
	}
	return replace(update)
}

func prepareStorageImage(programInfo *config.DcProgram, registry string) (string, error) {
	tagUrl := programInfo.OriginUrl
	// Prefer an archive from the DC network, then try the configured registries.
	for _, mCid := range programInfo.MirrCids {
		//Get the backup node address where the mcid file is located
		fileSize, addrInfos, err := blockchain.GetPeerAddrsForCid(mCid)
		if err != nil || len(addrInfos) == 0 {
			continue
		}
		tObj := &util.TransmitObj{
			TotalSize: uint64(fileSize),
			LogFlag:   true,
		}
		archive, createErr := os.CreateTemp("", "dcstorage-*.tar")
		if createErr != nil {
			log.Errorf("create temporary image archive: %v", createErr)
			continue
		}
		savePath := archive.Name()
		if closeErr := archive.Close(); closeErr != nil {
			os.Remove(savePath)
			log.Errorf("close temporary image archive: %v", closeErr)
			continue
		}
		err = util.DownloadFromIpfs(mCid, "", savePath, addrInfos, time.Hour, tObj)
		if err == nil {
			err = loadDcStorageImage(context.Background(), savePath)
			if err == nil {
				err = checkUpgradeImage(tagUrl)
			}
		}
		os.Remove(savePath)
		if err == nil {
			return tagUrl, nil
		}
		log.Warnf("prepare dcstorage image from %s: %v", mCid, err)
	}
	preferred, alternate := programInfo.OriginUrl, programInfo.MirrorUrl
	if registry == "cn" {
		preferred, alternate = alternate, preferred
	}
	var failures error
	for _, image := range []string{preferred, alternate} {
		if image == "" {
			continue
		}
		err := pullDcStorageNodeImage(image)
		if err == nil {
			err = checkUpgradeImage(image)
		}
		if err == nil {
			return image, nil
		}
		log.Warnf("prepare dcstorage image %s failed: %v", image, err)
		failures = errors.Join(failures, err)
	}
	return "", errors.Join(errors.New("no usable dcstorage upgrade image"), failures)
}

func prepareUpgradeServices(revision string, update *stagedImage) error {
	err := upgradeTransition(revision, func() error {
		if err := update.validateReady(); err != nil {
			return err
		}
		if err := prepareStorageDependenciesLocked(); err != nil {
			return err
		}
		// Only the enabled branch is safe here. Local startup may stop
		// dcstorage to release an old Badger Service datastore.
		if config.RunningConfig.BadgerServiceEnabled {
			if err := startBadgerServiceInDocker(); err != nil {
				return err
			}
		}
		// Restart the helper to reset its key-transfer flags.
		if err := stopUpgradeInDocker(); err != nil {
			return err
		}
		if storageUsesTEE() {
			return startDcupgradeInDocker()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if storageUsesTEE() {
		_, err = waitDcUpdateGetPeerSecret()
		if err != nil {
			return fmt.Errorf("prepare dcupgrade key transfer: %w", err)
		}
	}
	return nil
}

// Read-only recheck before requesting shutdown and before removing the node.
func checkUpgradeDependencies() error {
	if err := validateStorageStartup(); err != nil {
		return err
	}
	if _, err := util.HttpGetWithoutCheckCert(pccsHealthURL); err != nil {
		return fmt.Errorf("PCCS not ready for upgrade: %w", err)
	}
	if needsStorageReportAgentWith(config.RunningConfig.TeeReportServerImage, util.IsSgx2Support()) {
		running, err := checkContainerRunning(teeReportServerContainerName)
		if err != nil || !running {
			return errors.Join(errors.New("report agent not ready for upgrade"), err)
		}
	}
	if config.RunningConfig.BadgerServiceEnabled {
		ready, err := checkBadgerServiceStatus()
		if err != nil || !ready {
			return errors.Join(errors.New("Badger Service not ready for upgrade"), err)
		}
	} else {
		running, err := checkContainerRunning(badgerServiceContainerName)
		if err != nil || running {
			return errors.Join(errors.New("cannot confirm Badger Service stopped for local storage"), err)
		}
	}
	return nil
}

func checkUpgradeImage(image string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return util.CheckLocalImage(ctx, image)
}

// Docker may return HTTP 200 before reporting a failure in the JSON stream.
func checkImageStream(body io.Reader) error {
	decoder := json.NewDecoder(body)
	seen := false
	for {
		var msg struct {
			Error       string
			ErrorDetail *struct{ Message string }
			Status      string
			Stream      string
		}
		err := decoder.Decode(&msg)
		if err == io.EOF {
			if !seen {
				return errors.New("empty Docker image response")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Docker image response: %w", err)
		}
		if msg.Error != "" {
			return errors.New(msg.Error)
		}
		if msg.ErrorDetail != nil {
			return fmt.Errorf("Docker image error: %s", msg.ErrorDetail.Message)
		}
		if msg.Status != "" || msg.Stream != "" {
			seen = true
		}
	}
}

func pullDcStorageNodeImage(image string) error {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	log.Info("begin to pull new version dcstorage docker image: ", image)
	out, err := cli.ImagePull(ctx, image, types.ImagePullOptions{})
	if err != nil {
		if out != nil {
			out.Close()
		}
		return err
	}
	defer out.Close()
	if err := checkImageStream(out); err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	log.Infof("pulled dcstorage image %s", image)
	return nil
}

func loadDcStorageImage(ctx context.Context, imagePath string) error {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer cli.Close()
	imageReader, err := os.Open(imagePath)
	if err != nil {
		return fmt.Errorf("open Docker image archive %q: %w", imagePath, err)
	}
	defer imageReader.Close()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	response, err := cli.ImageLoad(ctx, imageReader, true)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return checkImageStream(response.Body)
}

// Determine whether the program is running by listening to the port
func GetPidWithListenPort(listenPort int) (pid int64, err error) {
	cmd := fmt.Sprintf("lsof -i:%d| awk '/LISTEN/ && !/awk/ {print $2}'", listenPort)
	//Check if the process is running
	out, err := exec.Command(cmd).Output()
	if err != nil {
		return
	}
	if out == nil {
		err = fmt.Errorf("no process on running")
		return
	}
	pid, err = strconv.ParseInt(string(out), 10, 32)
	return
}

// Use docker to start pccs
func runPccsInDocker() (err error) {
	listenPort := 8081
	//Check whether the port is already occupied
	pid, err := GetPidWithListenPort(listenPort)
	if err == nil && pid > 0 { //The port has been enabled, request data for testing
		_, err = util.HttpGetWithoutCheckCert(pccsHealthURL)
		if err != nil {
			log.Errorf("Can't start pccs for 8081 port is occupied")
		}
		return
	}
	apiKey := config.RunningConfig.PccsKey
	if len(apiKey) < 32 { //
		err = fmt.Errorf("pccs api key is invalid.goto https://api.portal.trustedservices.intel.com/provisioning-certification and click on 'Subscribe' to get pccs apikey,and then run ' dc pccs_api_key \"apikey\"' to config")
		fmt.Println("start pccs fail,err: ", err.Error())
		return
	}
	pcsUrl := "PCSURL=https://api.trustedservices.intel.com/sgx/certification/v4/"
	apiKeyStr := fmt.Sprintf("APIKEY=%s", apiKey)
	userPassStr := "USERPASS=$Dcnetio_user0$" //default password
	adminPassStr := "ADMINPASS=$Dcnetio_admin0$"
	ctx := context.Background()
	dataMount := mount.Mount{
		Type:   mount.TypeVolume,
		Source: pccsVolume,
		Target: "/opt/intel/pccs",
	}
	hostConfig := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{
			Name: "always",
		},
		NetworkMode: "host",
		Mounts:      []mount.Mount{dataMount},
	}
	cConfig := &container.Config{
		Image: config.RunningConfig.PccsImage,
		Env:   []string{pcsUrl, apiKeyStr, userPassStr, adminPassStr},
	}
	err = util.StartContainer(ctx, pccsContainerName, true, cConfig, hostConfig)
	//check if pccs is running
	if err == nil {
		startFlag := false
		log.Infof("wait for the successful startup of pccs.")
		fmt.Println("wait for the successful startup of pccs.")
		//wait for pccs to start
		for i := 0; i < 10; i++ {
			_, gerr := util.HttpGetWithoutCheckCert(pccsHealthURL)
			if gerr == nil {
				startFlag = true
				break
			}
			time.Sleep(2 * time.Second)
		}
		if !startFlag {
			err = fmt.Errorf("pccs start fail")
		}
	}
	return
}

// show Container log
func showContainerLog(containerName string, tnum int) {
	containerId, err := findContainerIdByName(containerName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "find container id error: %v\n", err)
		return
	}
	err = showLogsForContainer(containerId, tnum)
	if err != nil {
		fmt.Fprintf(os.Stderr, "show logs error: %v\n", err)
		return
	}
}

// Print the log of the specified container id in docker
func showLogsForContainer(containerId string, tnum int) error {
	cli, _ := client.NewClientWithOpts(client.FromEnv)
	defer cli.Close()
	if tnum == 0 { //Print the latest log of the container running
		execResp, err := cli.ContainerInspect(context.Background(), containerId)
		if err != nil { //Container does not exist
			return err
		}
		reader, err := cli.ContainerLogs(context.Background(), containerId, types.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true, Since: execResp.State.StartedAt})
		if err != nil {
			return err
		}
		defer reader.Close()
		_, err = io.Copy(os.Stdout, reader)
		if err != nil && err != io.EOF {
			return err
		}

	} else {
		reader, err := cli.ContainerLogs(context.Background(), containerId, types.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true, Tail: fmt.Sprintf("%d", tnum)})
		if err != nil {
			return err
		}
		defer reader.Close()
		_, err = stdcopy.StdCopy(os.Stdout, os.Stderr, reader)
		//	_, err = io.Copy(os.Stdout, reader)
		if err != nil && err != io.EOF {
			return err
		}
	}
	handleInterruptSignal()
	return nil
}

// find container id by Name
func findContainerIdByName(containerName string) (containerId string, err error) {
	cli, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return "", err
	}
	defer cli.Close()
	containers, err := cli.ContainerList(context.Background(), types.ContainerListOptions{All: true})
	if err != nil {
		return
	}
	for _, container := range containers {
		for _, name := range container.Names {
			if name == "/"+containerName {
				containerId = container.ID
				break
			}
		}
	}
	return
}

// handle interrupt signal
func handleInterruptSignal() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c
	log.Info("Interrupt signal received, shutting down...")
	os.Exit(0)
}
