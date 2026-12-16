package blockchain

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dcnetio/dc/config"
	gsrpc "github.com/dcnetio/go-substrate-rpc-client/v4"
	gethrpc "github.com/dcnetio/go-substrate-rpc-client/v4/gethrpc"
	"github.com/dcnetio/go-substrate-rpc-client/v4/rpc"
	"github.com/dcnetio/go-substrate-rpc-client/v4/types"
	"github.com/dcnetio/go-substrate-rpc-client/v4/types/codec"
	"github.com/dcnetio/gothreads-lib/core/thread"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	mbase "github.com/multiformats/go-multibase"
)

// Threaddb log information
type Loginfo struct {
	Logid []byte
	Size  uint64
}

type StoreunitInfo struct {
	//File size
	Size int64
	//type file type 1:file 2:threaddb
	Utype uint32
	//Backup node id list
	Peers map[string]struct{}
	//List of users who own the file
	Users map[string]struct{}
	Logs  map[string]uint64 //When utype is 2, store the log file information list
}

// File information storage structure on the blockchain
type BlockStoreunitInfo struct {
	//Backup node id list
	Peers []string
	//List of users who own the file
	Users []types.AccountID
	//File size
	Size int64
	//type file type 1:file 2:threaddb
	Utype uint32
	Logs  []Loginfo
}
type BlockPeerInfo struct { //Node information
	Req_account   types.AccountID
	Stash         types.AccountID
	Total_space   uint64
	Free_space    uint64
	Status        uint32
	Report_number uint32
	Staked_number uint32 //Staking time after node access request
	Reward_number uint32
	Ip_address    types.Bytes
}

// enclaveId 的数据结构
type EnclaveIdInfo struct {
	Blockheight uint32
	EnclaveId   []byte //Hexadecimal encoding of activities authorized by the enclavid technical committee
	Signature   []byte //Hexadecimal representation of signature sign(EnclaveId)
}

const chainRPCTimeout = 10 * time.Second

// The SDK uses context.Background for storage, metadata and system calls.
// Cap individual requests, including the metadata read inside rpc.NewRPC.
type chainClient struct {
	*gethrpc.Client
	url string
}

func (c *chainClient) URL() string { return c.url }
func (c *chainClient) Call(result any, method string, args ...any) error {
	return c.CallContext(context.Background(), result, method, args...)
}
func (c *chainClient) CallContext(ctx context.Context, result any, method string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, chainRPCTimeout)
	defer cancel()
	return c.Client.CallContext(ctx, result, method, args...)
}

var chainMu sync.Mutex
var gChainApi *gsrpc.SubstrateAPI
var gMeta *types.Metadata

func GetChainApi() (*gsrpc.SubstrateAPI, *types.Metadata, error) {
	chainMu.Lock()
	defer chainMu.Unlock()
	if gChainApi != nil && gMeta != nil {
		return gChainApi, gMeta, nil
	}
	url := config.RunningConfig.ChainWsUrl
	ctx, cancel := context.WithTimeout(context.Background(), chainRPCTimeout)
	defer cancel()
	conn, err := gethrpc.DialContext(ctx, url)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to blockchain: %w", err)
	}
	c := &chainClient{Client: conn, url: url}
	api, err := rpc.NewRPC(c)
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("initialize blockchain RPC: %w", err)
	}
	meta, err := api.State.GetMetadataLatest()
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("read blockchain metadata: %w", err)
	}
	gChainApi = &gsrpc.SubstrateAPI{RPC: api, Client: c}
	gMeta = meta
	return gChainApi, gMeta, nil
}

func ResetChainApi() {
	chainMu.Lock()
	defer chainMu.Unlock()
	if gChainApi != nil {
		gChainApi.Client.Close()
	}
	gChainApi = nil
	gMeta = nil
}

func GetConfigedDcStorageInfo() (*config.DcProgram, error) {
	api, meta, err := GetChainApi()
	if err != nil {
		return nil, err
	}
	if err := waitForChainSyncCompleted(api); err != nil {
		return nil, err
	}
	return getRecommendProgram(api, meta)
}

// Get program version information on the current blockchain
func getRecommendProgram(chainApi *gsrpc.SubstrateAPI, meta *types.Metadata) (programInfo *config.DcProgram, err error) {
	key, err := types.CreateStorageKey(meta, "DcNode", "DcProgram")
	if err != nil {
		return
	}
	programInfo = &config.DcProgram{}
	ok, err := chainApi.RPC.State.GetStorageLatest(key, programInfo)
	if err != nil { //Blockchain error
		return
	}
	if !ok {
		err = fmt.Errorf("get Program fail")
		return
	}
	return
}

func waitForChainSyncCompleted(api *gsrpc.SubstrateAPI) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return waitForChainReady(ctx, time.Second, func(ctx context.Context) (bool, error) {
		var health struct{ IsSyncing *bool }
		if err := api.Client.CallContext(ctx, &health, "system_health"); err != nil {
			return false, err
		}
		if health.IsSyncing == nil {
			return false, fmt.Errorf("missing isSyncing in chain health")
		}
		return !*health.IsSyncing, nil
	})
}

func waitForChainReady(ctx context.Context, interval time.Duration, ready func(context.Context) (bool, error)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for blockchain sync: %w", err)
		}
		ok, err := ready(ctx)
		if err != nil {
			return fmt.Errorf("read blockchain health: %w", err)
		}
		if ok {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for blockchain sync: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func GetPeerAddrsForCid(sCid string) (int64, []peer.AddrInfo, error) {
	api, meta, err := GetChainApi()
	if err != nil {
		return 0, nil, err
	}
	if err := waitForChainSyncCompleted(api); err != nil {
		return 0, nil, err
	}
	return getPeerAddrsForCid(sCid, api, meta)
}

// Object status query (including file and database status)
func getPeerAddrsForCid(sCid string, chainApi *gsrpc.SubstrateAPI, meta *types.Metadata) (fileSize int64, peerAddrInfos []peer.AddrInfo, err error) {
	if chainApi == nil {
		return 0, nil, fmt.Errorf("chain proxy not init")
	}
	if len(sCid) == 0 {
		return 0, nil, fmt.Errorf("invalid key")
	}
	fileIdBytes, _ := codec.Encode([]byte(sCid))
	key, err := types.CreateStorageKey(meta, "DcNode", "Files", fileIdBytes)
	if err != nil {
		return
	}
	var blockStroreunitInfo BlockStoreunitInfo
	ok, err := chainApi.RPC.State.GetStorageLatest(key, &blockStroreunitInfo)
	if err != nil { //Blockchain error
		return
	}
	if !ok {
		err = fmt.Errorf("get object fail")
		return
	}
	for _, pid := range blockStroreunitInfo.Peers {
		addrInfo, err := GetPeerAddrInfo(pid, chainApi, meta)
		if err != nil {
			continue
		}
		peerAddrInfos = append(peerAddrInfos, addrInfo)
	}
	fileSize = blockStroreunitInfo.Size
	return
}

// Get node address information
func GetPeerAddrInfo(peerid string, chainApi *gsrpc.SubstrateAPI, meta *types.Metadata) (addrInfo peer.AddrInfo, err error) {
	peerIdBytes, _ := codec.Encode([]byte(peerid))
	// //Get node information based on pubkey
	key, err := types.CreateStorageKey(meta, "DcNode", "Peers", peerIdBytes)
	if err != nil {
		return
	}
	var blockPeerInfo BlockPeerInfo
	ok, err := chainApi.RPC.State.GetStorageLatest(key, &blockPeerInfo)
	if err != nil {
		return
	}
	if !ok || len(blockPeerInfo.Ip_address) == 0 {
		return
	}
	ipAddresses := strings.Split(string(blockPeerInfo.Ip_address), ",")
	for _, ipAddr := range ipAddresses {
		pAddrInfo, err1 := peer.AddrInfoFromString(ipAddr)
		if err1 != nil {
			continue
		}
		return *pAddrInfo, nil
	}
	return

}

// Get a list of trusted storage nodes
func GetTrustStoragePeers() (peerAddrInfos []peer.AddrInfo, err error) {
	var chainApi *gsrpc.SubstrateAPI
	var meta *types.Metadata
	//Connect to the blockchain
	chainApi, meta, err = GetChainApi()
	if err != nil {
		return
	}
	key, err := types.CreateStorageKey(meta, "DcNode", "TrustedStorageNodes")
	if err != nil {
		return
	}
	var trustPeers []string
	ok, err := chainApi.RPC.State.GetStorageLatest(key, &trustPeers)
	if err != nil {
		return
	}
	if !ok {
		return
	}
	var addrInfo peer.AddrInfo
	for _, pidInfo := range trustPeers {
		if strings.Contains(pidInfo, "/ip") { //Carrying address information by default
			pAddrInfo, err1 := peer.AddrInfoFromString(string(pidInfo))
			if err1 != nil {
				err = err1
				return
			}
			addrInfo = *pAddrInfo
		} else {
			addrInfo, err = GetPeerAddrInfo(pidInfo, chainApi, meta)
			if err != nil {
				continue
			}
		}
		peerAddrInfos = append(peerAddrInfos, addrInfo)
	}
	return
}

// Distinguish an unavailable allowlist from an unapproved enclave. An RPC
// failure must not silently switch the operator's target to the chain version.
func CheckEnclaveID(ctx context.Context, enclaveID string) (bool, error) {
	api, meta, err := GetChainApi()
	if err != nil {
		return false, err
	}
	key, err := types.CreateStorageKey(meta, "DcNode", "EnclaveIds")
	if err != nil {
		return false, err
	}
	var raw string
	if err := api.Client.CallContext(ctx, &raw, "state_getStorage", key.Hex()); err != nil {
		return false, err
	}
	var entries []EnclaveIdInfo
	if err := codec.DecodeFromHex(raw, &entries); err != nil {
		return false, fmt.Errorf("decode EnclaveIds: %w", err)
	}
	return validEnclaveSignature(enclaveID, entries), nil
}

func IfEnclaveIdValid(ctx context.Context, enclaveID string) bool {
	valid, err := CheckEnclaveID(ctx, enclaveID)
	return err == nil && valid
}

func validEnclaveSignature(enclaveId string, enclaveIdInfos []EnclaveIdInfo) (validFlag bool) {
	//Generate the pubkey of the technical committee
	_, commitPubkeyBytes, err := mbase.Decode(config.CommitBasePubkey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v", err)
		return
	}
	cpubkey, err := crypto.UnmarshalEd25519PublicKey(commitPubkeyBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "client request secret fail, err: %v\n", err)
		return
	}
	commitPubkey := thread.NewLibp2pPubKey(cpubkey)
	for _, enclaveIdInfo := range enclaveIdInfos {
		if enclaveId != string(enclaveIdInfo.EnclaveId) {
			continue
		}
		_, signature, err := mbase.Decode(string(enclaveIdInfo.Signature))
		if err != nil {
			continue
		}
		ok, err := commitPubkey.Verify(enclaveIdInfo.EnclaveId, signature)
		if err != nil || !ok {
			continue
		}
		return true
	}
	return false
}

// Get the number of online nodes
func GetOnchainPeerNumber(ctx context.Context) (num uint32, err error) {
	chainApi, meta, err := GetChainApi()
	if err != nil {
		return
	}
	key, err := types.CreateStorageKey(meta, "DcNode", "OnchainPeerNumber")
	if err != nil {
		return
	}
	// GetStorageLatest uses a background context. Use the same RPC with
	// the caller's deadline and distinguish missing storage from an encoded zero.
	var raw string
	if err := chainApi.Client.CallContext(ctx, &raw, "state_getStorage", key.Hex()); err != nil {
		return 0, err
	}
	return decodeOnlineCount(raw)
}

func decodeOnlineCount(raw string) (uint32, error) {
	if len(raw) != 10 || !strings.HasPrefix(raw, "0x") {
		return 0, fmt.Errorf("missing or invalid DcNode.OnchainPeerNumber")
	}
	var num uint32
	if err := codec.DecodeFromHex(raw, &num); err != nil {
		return 0, fmt.Errorf("decode DcNode.OnchainPeerNumber: %w", err)
	}
	return num, nil
}
