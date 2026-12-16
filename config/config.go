package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	yaml "gopkg.in/yaml.v2"
)

//
//go:embed  "version.json"
var configVersion []byte
var GetVersion = func() (verStr string) {
	var version struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(configVersion, &version); err != nil {
		fmt.Println("unmarshal version.json error:", err)
	}
	verStr = version.Version
	return
}()

const Config_file_path = "/opt/dcnetio/etc/manage_config.yaml"
const defaultTeeReportServerImage = "ghcr.io/dcnetio/dcteereportserver:0.1.2"
const CommitBasePubkey = "bl3kr5jjklu2iijnmyhz7cy5lz3h5xhrlp7sim54bjhc4v3ztzfdq" //The pubkey used by the technical committee to release the upgraded version of dcstorage
// Node related program version information
type DcProgram struct {
	OriginUrl string   `yaml:"originUrl"` //Program download address
	MirrorUrl string   `yaml:"mirrorUrl"` //Program file download path mirror address, used as an alternative download address when nodes download program files.
	EnclaveId string   `yaml:"enclaveId"` //The tee enclaveid corresponding to the program
	Version   string   `yaml:"version"`   //Program version information
	MirrCids  []string `yaml:"mirrCids"`  //The cid list of the program file, the cid list of the docker image in the DC network
}

var RunningConfig = &DcManageConfig{
	ChainNodeName:        "",
	ValidatorFlag:        "",
	ChainSyncMode:        "full", //Blockchain synchronization mode supports full, fast, fast-unsafe, warp and defaults to fast
	ChainWsUrl:           "ws://127.0.0.1:9944",
	ChainRpcListenPort:   9944, //New version of chain node rpc listening port, default 9944
	PccsKey:              "",   //Subscription key for intel pccs service
	ChainImage:           "ghcr.io/dcnetio/dcchain:latest",
	NodeImage:            "ghcr.io/dcnetio/dcstorage:latest",
	BadgerServiceEnabled: false,
	BadgerServiceImage:   "ghcr.io/dcnetio/badger-service:latest",
	BadgerServiceMode:    "auto",
	UpgradeImage:         "ghcr.io/dcnetio/dcupgrade:latest",
	TeeReportServerImage: defaultTeeReportServerImage,
	PccsImage:            "ghcr.io/dcnetio/pccs:latest",
	Registry:             "ghcr.io/dcnetio",
	ChainBootNode:        "",
	ChainExposeFlag:      "", //Whether to enable the RPC port of the chain node to be exposed to the public network. It is not enabled by default.
	NewVersion: DcProgram{
		OriginUrl: "",
		MirrorUrl: "",
		EnclaveId: "",
		Version:   "",
		MirrCids:  []string{},
	},
}

type DcManageConfig struct {
	ChainNodeName        string    `yaml:"chainNodeName"`
	ValidatorFlag        string    `yaml:"validatorFlag"`
	ChainSyncMode        string    `yaml:"chainSyncMode"`
	ChainWsUrl           string    `yaml:"chainWsUrl"`
	ChainRpcListenPort   int       `yaml:"chainRpcListenPort"`
	PccsKey              string    `yaml:"pccsKey"`
	ChainImage           string    `yaml:"chainImage"`
	NodeImage            string    `yaml:"nodeImage"`
	BadgerServiceEnabled bool      `yaml:"badgerServiceEnabled"`
	BadgerServiceImage   string    `yaml:"badgerServiceImage"`
	BadgerServiceMode    string    `yaml:"badgerServiceMode"`
	UpgradeImage         string    `yaml:"upgradeImage"`
	TeeReportServerImage string    `yaml:"teeReportServerImage"`
	PccsImage            string    `yaml:"pccsImage"`
	Registry             string    `yaml:"registry"`
	ChainBootNode        string    `yaml:"chainBootNode"`
	ChainExposeFlag      string    `yaml:"chainExposeFlag"`
	NewVersion           DcProgram `yaml:"newVersion"`
}

func ReadConfig() (*DcManageConfig, error) {
	return ReadConfigFrom(Config_file_path)
}

func ReadConfigFrom(path string) (*DcManageConfig, error) {
	yamlFile, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manager config %q: %w", path, err)
	}
	// A missing field keeps the legacy default. An explicit empty string
	// opts out of managing the report container, including after an upgrade.
	localconfig := &DcManageConfig{TeeReportServerImage: defaultTeeReportServerImage}
	err = yaml.Unmarshal(yamlFile, localconfig)
	if err != nil {
		return nil, fmt.Errorf("parse manager config %q: %w", path, err)
	}
	// yaml.Marshal writes a nil slice as []. Keep the startup snapshot
	// stable when an upgrade saves nodeImage with mirrCids omitted.
	if localconfig.NewVersion.MirrCids == nil {
		localconfig.NewVersion.MirrCids = []string{}
	}
	if localconfig.BadgerServiceMode == "" {
		localconfig.BadgerServiceMode = "auto"
	}
	if localconfig.BadgerServiceMode != "auto" && localconfig.BadgerServiceMode != "tee" && localconfig.BadgerServiceMode != "native" {
		return nil, fmt.Errorf("badgerServiceMode must be auto, tee or native")
	}

	return localconfig, nil
}

func SaveConfig(config *DcManageConfig) (err error) {
	fileBytes, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshal manager config: %w", err)
	}
	err = os.WriteFile(Config_file_path, fileBytes, os.ModePerm)
	if err != nil {
		return fmt.Errorf("write manager config %q: %w", Config_file_path, err)
	}

	return nil
}
