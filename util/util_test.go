package util

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	specs "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestRequestedContainerDriftIgnoresUnrequestedDefaults(t *testing.T) {
	requestedConfig := &container.Config{Image: "dcstorage:current"}
	requestedHost := &container.HostConfig{}
	inspected := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{HostConfig: &container.HostConfig{NetworkMode: "default", RestartPolicy: container.RestartPolicy{Name: "no"}}},
		Config:            &container.Config{Image: "dcstorage:current", Cmd: []string{"default"}, User: "root"},
	}
	if drift := requestedContainerDrift(requestedConfig, requestedHost, inspected); len(drift) != 0 {
		t.Fatalf("Docker defaults must not cause drift: %v", drift)
	}
}

func TestRequestedContainerDriftDetectsMountChange(t *testing.T) {
	requestedConfig := &container.Config{Image: "dcstorage:current"}
	requestedHost := &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeBind, Source: "/new", Target: "/data"}}}
	inspected := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeBind, Source: "/old", Target: "/data"}}}},
		Config:            &container.Config{Image: "dcstorage:current"},
	}
	if drift := requestedContainerDrift(requestedConfig, requestedHost, inspected); len(drift) != 1 || drift[0] != "mounts" {
		t.Fatalf("expected mount drift, got %v", drift)
	}
}

func TestRequestedContainerDriftBindPropagation(t *testing.T) {
	for _, test := range []struct {
		name      string
		requested mount.Propagation
		wantDrift bool
	}{
		{name: "shared required", requested: mount.PropagationShared, wantDrift: true},
		{name: "default private"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requested := mount.Mount{Type: mount.TypeBind, Source: "/disks", Target: "/disks", BindOptions: &mount.BindOptions{Propagation: test.requested}}
			existing := requested
			existing.BindOptions = &mount.BindOptions{Propagation: mount.PropagationRPrivate}
			inspected := types.ContainerJSON{
				ContainerJSONBase: &types.ContainerJSONBase{HostConfig: &container.HostConfig{Mounts: []mount.Mount{existing}}},
				Config:            &container.Config{},
			}
			drift := requestedContainerDrift(&container.Config{}, &container.HostConfig{Mounts: []mount.Mount{requested}}, inspected)
			if test.wantDrift && !reflect.DeepEqual(drift, []string{"mounts"}) || !test.wantDrift && len(drift) != 0 {
				t.Fatalf("unexpected propagation drift: %v", drift)
			}
		})
	}
}

func TestRequestedContainerDriftHonorsNonNilEmptyCommand(t *testing.T) {
	requestedConfig := &container.Config{Image: "dcstorage:current", Cmd: []string{}, Entrypoint: []string{}}
	inspected := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{HostConfig: &container.HostConfig{}},
		Config:            &container.Config{Image: "dcstorage:current", Cmd: []string{"serve"}, Entrypoint: []string{"dcstorage"}},
	}
	if drift := requestedContainerDrift(requestedConfig, &container.HostConfig{}, inspected); !reflect.DeepEqual(drift, []string{"cmd", "entrypoint"}) {
		t.Fatalf("expected command and entrypoint drift, got %v", drift)
	}
}

func TestRequestedContainerDriftDetectsRequestedRuntimeFields(t *testing.T) {
	requestedConfig := &container.Config{
		Image:      "dcstorage:new",
		Cmd:        []string{"serve"},
		Entrypoint: []string{"dcstorage"},
		User:       "1000",
	}
	requestedHost := &container.HostConfig{
		NetworkMode:   "host",
		RestartPolicy: container.RestartPolicy{Name: "always"},
		Resources: container.Resources{Devices: []container.DeviceMapping{{
			PathOnHost: "/dev/sgx", PathInContainer: "/dev/sgx", CgroupPermissions: "rwm",
		}}},
	}
	inspected := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{HostConfig: &container.HostConfig{
			NetworkMode:   "bridge",
			RestartPolicy: container.RestartPolicy{Name: "no"},
			Resources: container.Resources{Devices: []container.DeviceMapping{{
				PathOnHost: "/dev/dri", PathInContainer: "/dev/dri", CgroupPermissions: "rwm",
			}}},
		}},
		Config: &container.Config{
			Image:      "dcstorage:old",
			Cmd:        []string{"old"},
			Entrypoint: []string{"old"},
			User:       "root",
		},
	}
	want := []string{"image", "cmd", "entrypoint", "user", "network", "restart policy", "devices"}
	if drift := requestedContainerDrift(requestedConfig, requestedHost, inspected); !reflect.DeepEqual(drift, want) {
		t.Fatalf("unexpected drift: got %v want %v", drift, want)
	}
}

type fakeContainerAPI struct {
	inspect       types.ContainerJSON
	list          []types.Container
	events        []string
	createdConfig *container.Config
	createdHost   *container.HostConfig
}

func (fake *fakeContainerAPI) ImageInspectWithRaw(context.Context, string) (types.ImageInspect, []byte, error) {
	return types.ImageInspect{}, nil, nil
}

func (fake *fakeContainerAPI) ContainerList(context.Context, types.ContainerListOptions) ([]types.Container, error) {
	if fake.list != nil {
		return fake.list, nil
	}
	return []types.Container{{ID: "old", Names: []string{"/dcstorage"}}}, nil
}

func (fake *fakeContainerAPI) ContainerCreate(_ context.Context, config *container.Config, hostConfig *container.HostConfig, _ *network.NetworkingConfig, _ *specs.Platform, _ string) (container.CreateResponse, error) {
	fake.events = append(fake.events, "create")
	fake.createdConfig = config
	fake.createdHost = hostConfig
	return container.CreateResponse{ID: "new"}, nil
}

func (fake *fakeContainerAPI) ContainerInspect(_ context.Context, id string) (types.ContainerJSON, error) {
	if id == "new" {
		return types.ContainerJSON{ContainerJSONBase: &types.ContainerJSONBase{State: &types.ContainerState{}}, Config: fake.createdConfig}, nil
	}
	return fake.inspect, nil
}

func (fake *fakeContainerAPI) ContainerStop(context.Context, string, container.StopOptions) error {
	fake.events = append(fake.events, "stop")
	return nil
}

func (fake *fakeContainerAPI) ContainerRemove(context.Context, string, types.ContainerRemoveOptions) error {
	fake.events = append(fake.events, "remove")
	return nil
}

func (fake *fakeContainerAPI) ContainerStart(context.Context, string, types.ContainerStartOptions) error {
	fake.events = append(fake.events, "start")
	return nil
}

func TestStartContainerDriftRequiresExplicitRecreation(t *testing.T) {
	requestedConfig := &container.Config{Image: "dcstorage:current", Entrypoint: []string{"dcstorage"}}
	requestedHost := &container.HostConfig{NetworkMode: "host"}
	newFake := func() *fakeContainerAPI {
		return &fakeContainerAPI{inspect: types.ContainerJSON{
			ContainerJSONBase: &types.ContainerJSONBase{
				State:      &types.ContainerState{Running: true},
				HostConfig: &container.HostConfig{NetworkMode: "bridge"},
			},
			Config: &container.Config{Image: "dcstorage:current", Entrypoint: []string{"dcstorage"}},
		}}
	}

	withoutRemoval := newFake()
	err := startContainer(context.Background(), withoutRemoval, "dcstorage", false, requestedConfig, requestedHost)
	if err == nil || !strings.Contains(err.Error(), "recreation required") {
		t.Fatalf("expected explicit recreation error, got %v", err)
	}
	if len(withoutRemoval.events) != 0 {
		t.Fatalf("drift rejection must not mutate or start the container: %v", withoutRemoval.events)
	}

	withRemoval := newFake()
	if err := startContainer(context.Background(), withRemoval, "dcstorage", true, requestedConfig, requestedHost); err != nil {
		t.Fatalf("replace stale container: %v", err)
	}
	if want := []string{"stop", "remove", "create", "start"}; !reflect.DeepEqual(withRemoval.events, want) {
		t.Fatalf("unexpected replacement lifecycle: got %v want %v", withRemoval.events, want)
	}
}

func TestRemoveContainerRejectsMissingState(t *testing.T) {
	fake := &fakeContainerAPI{
		list:    []types.Container{{ID: "old", Names: []string{"/dcstorage"}}},
		inspect: types.ContainerJSON{ContainerJSONBase: &types.ContainerJSONBase{}},
	}
	if err := removeContainer(context.Background(), fake, "dcstorage"); err == nil || !strings.Contains(err.Error(), "malformed inspect response") {
		t.Fatalf("expected missing state error, got %v", err)
	}
	if len(fake.events) != 0 {
		t.Fatalf("malformed inspect response caused mutation: %v", fake.events)
	}
}

func TestReplacementImagePreflightHTTP(t *testing.T) {
	for _, available := range []bool{false, true} {
		t.Run(fmt.Sprint(available), func(t *testing.T) {
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests = append(requests, request.Method+" "+request.URL.Path)
				writer.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(request.URL.Path, "/containers/json"):
					fmt.Fprint(writer, `[{"Id":"old","Names":["/dcstorage"]}]`)
				case strings.HasSuffix(request.URL.Path, "/containers/old/json"):
					fmt.Fprint(writer, `{"Id":"old","State":{"Running":true},"Config":{"Image":"old"},"HostConfig":{}}`)
				case strings.Contains(request.URL.Path, "/images/"):
					if !available {
						writer.WriteHeader(http.StatusNotFound)
						fmt.Fprint(writer, `{"message":"image missing"}`)
					} else {
						fmt.Fprint(writer, `{"Id":"replacement"}`)
					}
				case strings.HasSuffix(request.URL.Path, "/containers/create"):
					fmt.Fprint(writer, `{"Id":"new"}`)
				case strings.HasSuffix(request.URL.Path, "/containers/new/json"):
					fmt.Fprint(writer, `{"Id":"new","State":{"Running":false}}`)
				default:
					writer.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.41"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			err = startContainer(context.Background(), cli, "dcstorage", true, &container.Config{Image: "replacement"}, &container.HostConfig{})
			if available && err != nil || !available && err == nil {
				t.Fatalf("available=%t err=%v requests=%v", available, err, requests)
			}
			if !available {
				for _, request := range requests {
					if !strings.HasPrefix(request, "GET ") {
						t.Fatalf("missing image caused mutation: %v", requests)
					}
				}
			} else if len(requests) < 4 || !strings.Contains(requests[2], "/images/") || !strings.HasSuffix(requests[3], "/stop") {
				t.Fatalf("image must be inspected before stop: %v", requests)
			}
		})
	}
}
