package acloud

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/go-cty/cty/gocty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"

	"github.com/avisi-cloud/go-client/pkg/acloudapi"
)

const testNodePoolID = 7

// fakeNodePoolAPI is a minimal API for one cluster with one node pool. It records the raw request bodies so
// tests can check which JSON keys the provider sends, and applies them like the API does.
type fakeNodePoolAPI struct {
	t      *testing.T
	server *httptest.Server

	mu                    sync.Mutex
	bootDiskSource        acloudapi.NodePoolBootDiskSource
	volumeSize            *int
	securityUpdatesOnJoin acloudapi.NodePoolSecurityUpdatesOnJoin
	enableNodeReboots     bool
	nodeRebootStrategy    acloudapi.NodePoolRebootStrategy
	autoScaling           bool
	minSize               int
	maxSize               int
	nodeAutoReplacement   bool
	upgradeStrategy       acloudapi.NodePoolUpgradeStrategy
	taints                []acloudapi.NodeTaint
	labels                map[string]string
	extraNodePools        []acloudapi.NodePool
	requests              int
	createBodies          []map[string]json.RawMessage
	updateBodies          []map[string]json.RawMessage
}

func newFakeNodePoolAPI(t *testing.T) *fakeNodePoolAPI {
	t.Helper()
	api := &fakeNodePoolAPI{
		t:                   t,
		minSize:             1,
		maxSize:             1,
		nodeAutoReplacement: true,
		upgradeStrategy:     acloudapi.NodePoolUpgradeStrategyReplace,
		// The default of the provider, so that a plan without the setting has no diff.
		securityUpdatesOnJoin: acloudapi.NodePoolSecurityUpdatesOnJoinOff,
	}
	clusterPath := "/api/v1/orgs/" + testOrg + "/clusters/" + testEnvironment + "/" + testClusterSlug
	poolsPath := clusterPath + "/pools"

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+clusterPath, func(w http.ResponseWriter, r *http.Request) {
		api.record(r, nil)
		api.writeJSON(w, acloudapi.Cluster{Slug: testClusterSlug, EnvironmentSlug: testEnvironment, CustomerSlug: testOrg})
	})
	mux.HandleFunc("GET "+poolsPath, func(w http.ResponseWriter, r *http.Request) {
		api.record(r, nil)
		api.writeJSON(w, append([]acloudapi.NodePool{api.nodePool()}, api.extraNodePools...))
	})
	mux.HandleFunc("POST "+poolsPath, func(w http.ResponseWriter, r *http.Request) {
		api.apply(api.record(r, &api.createBodies))
		api.writeJSON(w, api.nodePool())
	})
	mux.HandleFunc("PUT "+poolsPath+"/"+strconv.Itoa(testNodePoolID), func(w http.ResponseWriter, r *http.Request) {
		api.apply(api.record(r, &api.updateBodies))
		api.writeJSON(w, api.nodePool())
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})

	api.server = httptest.NewServer(mux)
	t.Cleanup(api.server.Close)
	return api
}

func (api *fakeNodePoolAPI) meta() ConfiguredProvider {
	return ConfiguredProvider{
		Client:       acloudapi.NewClient(nil, acloudapi.ClientOpts{APIUrl: api.server.URL}),
		Organisation: testOrg,
	}
}

func (api *fakeNodePoolAPI) record(r *http.Request, bodies *[]map[string]json.RawMessage) map[string]json.RawMessage {
	api.mu.Lock()
	defer api.mu.Unlock()
	api.requests++
	if bodies == nil {
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		api.t.Errorf("failed to read request body: %v", err)
	}
	body := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &body); err != nil {
		api.t.Errorf("failed to unmarshal request body %q: %v", raw, err)
	}
	*bodies = append(*bodies, body)
	return body
}

// apply stores the sent boot disk, join update and node reboot settings; like the API, choosing the node type disk clears the size.
func (api *fakeNodePoolAPI) apply(body map[string]json.RawMessage) {
	api.mu.Lock()
	defer api.mu.Unlock()
	if raw, ok := body["bootDiskSource"]; ok {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			api.t.Errorf("bootDiskSource in request body is not a string: %s", raw)
		}
		bootDiskSource, err := acloudapi.ParseNodePoolBootDiskSource(value)
		if err != nil {
			api.t.Errorf("invalid bootDiskSource in request body: %v", err)
		}
		api.bootDiskSource = bootDiskSource
		if bootDiskSource == acloudapi.NodePoolBootDiskSourceNodeTypeDisk {
			api.volumeSize = nil
		}
	}
	if raw, ok := body["volumeSize"]; ok {
		var value int
		if err := json.Unmarshal(raw, &value); err != nil {
			api.t.Errorf("volumeSize in request body is not a number: %s", raw)
		}
		api.volumeSize = &value
	}
	if raw, ok := body["securityUpdatesOnJoin"]; ok {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			api.t.Errorf("securityUpdatesOnJoin in request body is not a string: %s", raw)
		}
		securityUpdatesOnJoin, err := acloudapi.ParseNodePoolSecurityUpdatesOnJoin(value)
		if err != nil {
			api.t.Errorf("invalid securityUpdatesOnJoin in request body: %v", err)
		}
		api.securityUpdatesOnJoin = securityUpdatesOnJoin
	}
	// Unlike the other settings, a request without enableNodeReboots turns it off.
	api.enableNodeReboots = false
	if raw, ok := body["enableNodeReboots"]; ok {
		if err := json.Unmarshal(raw, &api.enableNodeReboots); err != nil {
			api.t.Errorf("enableNodeReboots in request body is not a boolean: %s", raw)
		}
	}
	if raw, ok := body["nodeRebootStrategy"]; ok {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			api.t.Errorf("nodeRebootStrategy in request body is not a string: %s", raw)
		}
		nodeRebootStrategy, err := acloudapi.ParseNodePoolRebootStrategy(value)
		if err != nil {
			api.t.Errorf("invalid nodeRebootStrategy in request body: %v", err)
		}
		api.nodeRebootStrategy = nodeRebootStrategy
	}
	api.applySizeAndUpgrades(body)
}

func (api *fakeNodePoolAPI) applySizeAndUpgrades(body map[string]json.RawMessage) {
	raw, err := json.Marshal(body)
	if err != nil {
		api.t.Errorf("failed to marshal request body: %v", err)
	}
	var request acloudapi.CreateNodePool
	if err := json.Unmarshal(raw, &request); err != nil {
		api.t.Errorf("failed to unmarshal request body %q: %v", raw, err)
	}
	if request.Name == "" {
		api.t.Error("the API refuses a request without a name")
	}
	if !request.AutoScaling && request.MinSize != request.MaxSize {
		api.t.Errorf("the API refuses different sizes without auto scaling: %d and %d", request.MinSize, request.MaxSize)
	}
	api.autoScaling = request.AutoScaling
	api.minSize = request.MinSize
	api.maxSize = request.MaxSize
	api.nodeAutoReplacement = request.NodeAutoReplacement
	if request.UpgradeStrategy != "" {
		api.upgradeStrategy = request.UpgradeStrategy
	}
	api.taints = request.Taints
	api.labels = request.Labels
}

func (api *fakeNodePoolAPI) nodePool() acloudapi.NodePool {
	api.mu.Lock()
	defer api.mu.Unlock()
	return acloudapi.NodePool{
		ID:                    testNodePoolID,
		Identity:              "nodepool-uuid",
		Name:                  "workers",
		NodeSize:              "s5.small",
		AutoScaling:           api.autoScaling,
		MinSize:               api.minSize,
		MaxSize:               api.maxSize,
		NodeAutoReplacement:   api.nodeAutoReplacement,
		UpgradeStrategy:       api.upgradeStrategy,
		Taints:                api.taints,
		Labels:                api.labels,
		BootDiskSource:        api.bootDiskSource,
		VolumeSize:            api.volumeSize,
		SecurityUpdatesOnJoin: api.securityUpdatesOnJoin,
		EnableNodeReboots:     api.enableNodeReboots,
		NodeRebootStrategy:    api.nodeRebootStrategy,
	}
}

func (api *fakeNodePoolAPI) writeJSON(w http.ResponseWriter, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		api.t.Errorf("failed to encode response: %v", err)
	}
}

func nodepoolConfig(extra map[string]interface{}) map[string]interface{} {
	raw := map[string]interface{}{
		"environment":      testEnvironment,
		"cluster":          testClusterSlug,
		"name":             "workers",
		"node_size":        "s5.small",
		"upgrade_strategy": string(acloudapi.NodePoolUpgradeStrategyReplace),
	}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

// nodepoolRawConfig builds the config as the cty value Terraform sends, which the SDK puts in RawConfig during a plan.
func nodepoolRawConfig(t *testing.T, config map[string]interface{}) cty.Value {
	t.Helper()
	attributes := map[string]cty.Value{}
	for name, attributeType := range resourceNodepool().CoreConfigSchema().ImpliedType().AttributeTypes() {
		value, ok := config[name]
		if !ok {
			attributes[name] = cty.NullVal(attributeType)
			continue
		}
		ctyValue, err := gocty.ToCtyValue(value, attributeType)
		if err != nil {
			t.Fatalf("cannot convert %s=%v: %v", name, value, err)
		}
		attributes[name] = ctyValue
	}
	return cty.ObjectVal(attributes)
}

// nodepoolState returns the state of an existing node pool. An empty bootDiskSource leaves both boot disk attributes
// out, and the node reboot attributes are always left out, like state written by a provider version without them.
func nodepoolState(t *testing.T, bootDiskSource acloudapi.NodePoolBootDiskSource, volumeSize int) *terraform.InstanceState {
	t.Helper()
	d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, nodepoolConfig(nil))
	d.SetId(strconv.Itoa(testNodePoolID))
	d.Set("identity", "nodepool-uuid")
	state := d.State()
	delete(state.Attributes, "boot_disk_source")
	delete(state.Attributes, "volume_size")
	delete(state.Attributes, "enable_node_reboots")
	delete(state.Attributes, "node_reboot_strategy")
	if bootDiskSource != "" {
		state.Attributes["boot_disk_source"] = string(bootDiskSource)
		state.Attributes["volume_size"] = strconv.Itoa(volumeSize)
	}
	return state
}

// planNodepool plans config against state the way Terraform does, including RawConfig.
func planNodepool(t *testing.T, state *terraform.InstanceState, config map[string]interface{}, meta interface{}) (*terraform.InstanceDiff, error) {
	t.Helper()
	state.RawConfig = nodepoolRawConfig(t, config)
	return resourceNodepool().Diff(context.Background(), state, terraform.NewResourceConfigRaw(config), meta)
}

func intPointer(value int) *int {
	return &value
}

func TestResourceNodepoolBootDiskSchema(t *testing.T) {
	if err := Provider().InternalValidate(); err != nil {
		t.Fatalf("provider schema is invalid: %v", err)
	}

	for name, wantType := range map[string]schema.ValueType{"boot_disk_source": schema.TypeString, "volume_size": schema.TypeInt} {
		s := resourceNodepool().Schema[name]
		if s == nil {
			t.Fatalf("%s is missing from the acloud_nodepool resource schema", name)
		}
		if s.Type != wantType || !s.Optional || !s.Computed || s.ForceNew || s.Default != nil {
			t.Fatalf("%s must be an optional, computed, in-place updatable attribute without default, got %+v", name, s)
		}

		ds := dataSourceNodepool().Schema[name]
		if ds == nil {
			t.Fatalf("%s is missing from the acloud_nodepool data source schema", name)
		}
		if ds.Type != wantType || !ds.Computed || ds.Optional || ds.Required {
			t.Fatalf("data source %s must be computed, got %+v", name, ds)
		}
	}
}

func TestResourceNodepoolBootDiskValidation(t *testing.T) {
	tests := []struct {
		name    string
		config  map[string]interface{}
		wantErr string
	}{
		{name: "unknown boot_disk_source", config: map[string]interface{}{"boot_disk_source": "NETWORK_VOLUME"}, wantErr: "boot_disk_source"},
		{name: "uppercase boot_disk_source", config: map[string]interface{}{"boot_disk_source": "VOLUME"}, wantErr: "boot_disk_source"},
		{name: "empty boot_disk_source", config: map[string]interface{}{"boot_disk_source": ""}, wantErr: "boot_disk_source"},
		{name: "zero volume_size", config: map[string]interface{}{"volume_size": 0}, wantErr: "volume_size"},
		{name: "negative volume_size", config: map[string]interface{}{"volume_size": -5}, wantErr: "volume_size"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(tt.config)))
			if !diags.HasError() {
				t.Fatalf("expected %v to be rejected", tt.config)
			}
			if got := fmt.Sprint(diags); !strings.Contains(got, tt.wantErr) {
				t.Fatalf("expected an error about %s, got %v", tt.wantErr, got)
			}
			if api.requests != 0 {
				t.Fatalf("expected no API calls during validation, got %d", api.requests)
			}
		})
	}

	for _, value := range acloudapi.AllNodePoolBootDiskSources {
		t.Run("valid "+string(value), func(t *testing.T) {
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(map[string]interface{}{"boot_disk_source": string(value)})))
			if diags.HasError() {
				t.Fatalf("expected %q to be valid, got %v", value, diags)
			}
		})
	}
}

func TestResourceNodepoolVolumeSizeWithNodeTypeDiskIsRefused(t *testing.T) {
	config := nodepoolConfig(map[string]interface{}{"boot_disk_source": "node-type-disk", "volume_size": 80})
	for name, state := range map[string]*terraform.InstanceState{
		"new node pool":      {},
		"existing node pool": nodepoolState(t, acloudapi.NodePoolBootDiskSourceVolume, 80),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planNodepool(t, state, config, nil)
			if err == nil || !strings.Contains(err.Error(), `volume_size can not be used with boot_disk_source "node-type-disk"`) {
				t.Fatalf("expected the combination to be refused, got %v", err)
			}
		})
	}
}

func TestResourceNodepoolCreateBootDisk(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]interface{}
		// wantBootDiskSource and wantVolumeSize are the expected JSON values; empty means the key must be left out.
		wantBootDiskSource string
		wantVolumeSize     string
	}{
		{name: "not configured leaves both out", config: nodepoolConfig(nil)},
		{name: "node-type-disk is sent without a size", config: nodepoolConfig(map[string]interface{}{"boot_disk_source": "node-type-disk"}), wantBootDiskSource: `"node-type-disk"`},
		{name: "volume with a size sends both", config: nodepoolConfig(map[string]interface{}{"boot_disk_source": "volume", "volume_size": 80}), wantBootDiskSource: `"volume"`, wantVolumeSize: "80"},
		{name: "only a size sends only the size", config: nodepoolConfig(map[string]interface{}{"volume_size": 120}), wantVolumeSize: "120"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, tt.config)

			if diags := resourceNodepoolCreate(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			if len(api.createBodies) != 1 {
				t.Fatalf("expected 1 create request, got %d", len(api.createBodies))
			}
			assertJSONKey(t, api.createBodies[0], "bootDiskSource", tt.wantBootDiskSource)
			assertJSONKey(t, api.createBodies[0], "volumeSize", tt.wantVolumeSize)
		})
	}
}

func TestResourceNodepoolReadBootDisk(t *testing.T) {
	tests := []struct {
		name               string
		bootDiskSource     acloudapi.NodePoolBootDiskSource
		volumeSize         *int
		wantBootDiskSource string
		wantVolumeSize     int
	}{
		{name: "node type disk", bootDiskSource: acloudapi.NodePoolBootDiskSourceNodeTypeDisk, wantBootDiskSource: "node-type-disk"},
		{name: "volume with a size", bootDiskSource: acloudapi.NodePoolBootDiskSourceVolume, volumeSize: intPointer(80), wantBootDiskSource: "volume", wantVolumeSize: 80},
		{name: "volume with the default size", bootDiskSource: acloudapi.NodePoolBootDiskSourceVolume, wantBootDiskSource: "volume"},
		{name: "provider without boot disk choices"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.bootDiskSource = tt.bootDiskSource
			api.volumeSize = tt.volumeSize

			d := resourceNodepool().Data(nodepoolState(t, "", 0))
			if diags := resourceNodepoolRead(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			ds := schema.TestResourceDataRaw(t, dataSourceNodepool().Schema, map[string]interface{}{
				"name":        "workers",
				"environment": testEnvironment,
				"cluster":     testClusterSlug,
			})
			if diags := dataNodepoolRead(context.Background(), ds, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			for kind, data := range map[string]*schema.ResourceData{"resource": d, "data source": ds} {
				if got := data.Get("boot_disk_source").(string); got != tt.wantBootDiskSource {
					t.Fatalf("%s boot_disk_source = %q, want %q", kind, got, tt.wantBootDiskSource)
				}
				if got := data.Get("volume_size").(int); got != tt.wantVolumeSize {
					t.Fatalf("%s volume_size = %d, want %d", kind, got, tt.wantVolumeSize)
				}
			}
		})
	}
}

func TestResourceNodepoolUpdateBootDisk(t *testing.T) {
	tests := []struct {
		name string
		// stateSource and stateSize are on the API and in state.
		stateSource acloudapi.NodePoolBootDiskSource
		stateSize   int
		config      map[string]interface{}
		// wantBootDiskSource and wantVolumeSize are the expected JSON values; empty means the key must be left out.
		wantBootDiskSource string
		wantVolumeSize     string
		wantStateSource    string
		wantStateSize      int
	}{
		{
			name:               "switch to the node type disk sends only the source",
			stateSource:        acloudapi.NodePoolBootDiskSourceVolume,
			stateSize:          80,
			config:             nodepoolConfig(map[string]interface{}{"boot_disk_source": "node-type-disk"}),
			wantBootDiskSource: `"node-type-disk"`,
			wantStateSource:    "node-type-disk",
			wantStateSize:      0,
		},
		{
			name:            "changed size is sent alone",
			stateSource:     acloudapi.NodePoolBootDiskSourceVolume,
			stateSize:       80,
			config:          nodepoolConfig(map[string]interface{}{"boot_disk_source": "volume", "volume_size": 100}),
			wantVolumeSize:  "100",
			wantStateSource: "volume",
			wantStateSize:   100,
		},
		{
			name:               "switch to a volume with a size sends both",
			stateSource:        acloudapi.NodePoolBootDiskSourceNodeTypeDisk,
			config:             nodepoolConfig(map[string]interface{}{"boot_disk_source": "volume", "volume_size": 120}),
			wantBootDiskSource: `"volume"`,
			wantVolumeSize:     "120",
			wantStateSource:    "volume",
			wantStateSize:      120,
		},
		{
			name:            "unchanged configured values are left out",
			stateSource:     acloudapi.NodePoolBootDiskSourceVolume,
			stateSize:       80,
			config:          nodepoolConfig(map[string]interface{}{"boot_disk_source": "volume", "volume_size": 80, "node_count": 2}),
			wantStateSource: "volume",
			wantStateSize:   80,
		},
		{
			name:            "not configured values are left out",
			stateSource:     acloudapi.NodePoolBootDiskSourceNodeTypeDisk,
			config:          nodepoolConfig(map[string]interface{}{"node_count": 2}),
			wantStateSource: "node-type-disk",
			wantStateSize:   0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := resourceNodepool()
			api := newFakeNodePoolAPI(t)
			api.bootDiskSource = tt.stateSource
			if tt.stateSize != 0 {
				api.volumeSize = intPointer(tt.stateSize)
			}
			meta := api.meta()

			state := nodepoolState(t, tt.stateSource, tt.stateSize)
			diff, err := planNodepool(t, state, tt.config, meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil || diff.Empty() {
				t.Fatal("expected a diff")
			}
			if diff.RequiresNew() {
				t.Fatalf("expected an in-place update, got a replacement: %v", diff)
			}

			newState, diags := r.Apply(context.Background(), state, diff, meta)
			if diags.HasError() {
				t.Fatalf("unexpected apply error: %v", diags)
			}
			if len(api.updateBodies) != 1 {
				t.Fatalf("expected 1 update request, got %d", len(api.updateBodies))
			}
			assertJSONKey(t, api.updateBodies[0], "bootDiskSource", tt.wantBootDiskSource)
			assertJSONKey(t, api.updateBodies[0], "volumeSize", tt.wantVolumeSize)

			if got := newState.Attributes["boot_disk_source"]; got != tt.wantStateSource {
				t.Fatalf("boot_disk_source in state after update = %q, want %q", got, tt.wantStateSource)
			}
			if got := newState.Attributes["volume_size"]; got != strconv.Itoa(tt.wantStateSize) {
				t.Fatalf("volume_size in state after update = %q, want %d", got, tt.wantStateSize)
			}
		})
	}
}

func TestResourceNodepoolSwitchToNodeTypeDiskPlansVolumeSizeAsUnknown(t *testing.T) {
	state := nodepoolState(t, acloudapi.NodePoolBootDiskSourceVolume, 80)
	diff, err := planNodepool(t, state, nodepoolConfig(map[string]interface{}{"boot_disk_source": "node-type-disk"}), nil)
	if err != nil {
		t.Fatalf("unexpected plan error: %v", err)
	}
	attr := diff.Attributes["volume_size"]
	if attr == nil || !attr.NewComputed {
		t.Fatalf("expected volume_size to be known after apply, got %#v", attr)
	}
}

func TestResourceNodepoolBootDiskNotConfiguredDiff(t *testing.T) {
	tests := map[string]struct {
		source acloudapi.NodePoolBootDiskSource
		size   int
	}{
		"node type disk":            {source: acloudapi.NodePoolBootDiskSourceNodeTypeDisk},
		"volume with a size":        {source: acloudapi.NodePoolBootDiskSourceVolume, size: 80},
		"volume with the default":   {source: acloudapi.NodePoolBootDiskSourceVolume},
		"state without the setting": {},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			diff, err := planNodepool(t, nodepoolState(t, tt.source, tt.size), nodepoolConfig(nil), nil)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil {
				return
			}
			for _, attribute := range []string{"boot_disk_source", "volume_size"} {
				if attr := diff.Attributes[attribute]; attr != nil && (attr.Old != attr.New || attr.NewComputed) {
					t.Fatalf("expected no diff for %s when it is not configured, got %#v", attribute, attr)
				}
			}
		})
	}
}

func TestResourceNodepoolSecurityUpdatesOnJoinValidation(t *testing.T) {
	for _, value := range []string{"", "off", "REBOOT", "INSTALL_AND_UPGRADE"} {
		t.Run(fmt.Sprintf("invalid %q", value), func(t *testing.T) {
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(map[string]interface{}{"security_updates_on_join": value})))
			if !diags.HasError() {
				t.Fatalf("expected %q to be rejected", value)
			}
			if got := fmt.Sprint(diags); !strings.Contains(got, "security_updates_on_join") {
				t.Fatalf("expected an error about security_updates_on_join, got %v", got)
			}
		})
	}

	for _, value := range []string{"OFF", "INSTALL", "INSTALL_AND_REBOOT", "UPGRADE", "UPGRADE_AND_REBOOT"} {
		t.Run("valid "+value, func(t *testing.T) {
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(map[string]interface{}{"security_updates_on_join": value})))
			if diags.HasError() {
				t.Fatalf("expected %q to be valid, got %v", value, diags)
			}
		})
	}
}

func TestResourceNodepoolCreateSecurityUpdatesOnJoin(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]interface{}
		want   string
	}{
		{name: "not configured sends OFF", config: nodepoolConfig(nil), want: "OFF"},
		{name: "INSTALL", config: nodepoolConfig(map[string]interface{}{"security_updates_on_join": "INSTALL"}), want: "INSTALL"},
		{name: "INSTALL_AND_REBOOT", config: nodepoolConfig(map[string]interface{}{"security_updates_on_join": "INSTALL_AND_REBOOT"}), want: "INSTALL_AND_REBOOT"},
		{name: "UPGRADE", config: nodepoolConfig(map[string]interface{}{"security_updates_on_join": "UPGRADE"}), want: "UPGRADE"},
		{name: "UPGRADE_AND_REBOOT", config: nodepoolConfig(map[string]interface{}{"security_updates_on_join": "UPGRADE_AND_REBOOT"}), want: "UPGRADE_AND_REBOOT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, tt.config)

			if diags := resourceNodepoolCreate(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			if len(api.createBodies) != 1 {
				t.Fatalf("expected 1 create request, got %d", len(api.createBodies))
			}
			assertJSONKey(t, api.createBodies[0], "securityUpdatesOnJoin", `"`+tt.want+`"`)
			if got := d.Get("security_updates_on_join").(string); got != tt.want {
				t.Fatalf("security_updates_on_join in state after create = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResourceNodepoolReadSecurityUpdatesOnJoin(t *testing.T) {
	for _, value := range acloudapi.AllNodePoolSecurityUpdatesOnJoin {
		t.Run(string(value), func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.securityUpdatesOnJoin = value

			d := resourceNodepool().Data(nodepoolState(t, "", 0))
			if diags := resourceNodepoolRead(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			ds := schema.TestResourceDataRaw(t, dataSourceNodepool().Schema, map[string]interface{}{
				"name":        "workers",
				"environment": testEnvironment,
				"cluster":     testClusterSlug,
			})
			if diags := dataNodepoolRead(context.Background(), ds, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			for kind, data := range map[string]*schema.ResourceData{"resource": d, "data source": ds} {
				if got := data.Get("security_updates_on_join").(string); got != string(value) {
					t.Fatalf("%s security_updates_on_join = %q, want %q", kind, got, value)
				}
			}
		})
	}
}

func TestResourceNodepoolUpdateSecurityUpdatesOnJoin(t *testing.T) {
	tests := []struct {
		from acloudapi.NodePoolSecurityUpdatesOnJoin
		to   acloudapi.NodePoolSecurityUpdatesOnJoin
	}{
		{from: acloudapi.NodePoolSecurityUpdatesOnJoinOff, to: acloudapi.NodePoolSecurityUpdatesOnJoinUpgrade},
		{from: acloudapi.NodePoolSecurityUpdatesOnJoinInstall, to: acloudapi.NodePoolSecurityUpdatesOnJoinUpgradeAndReboot},
		{from: acloudapi.NodePoolSecurityUpdatesOnJoinUpgradeAndReboot, to: acloudapi.NodePoolSecurityUpdatesOnJoinInstallAndReboot},
		{from: acloudapi.NodePoolSecurityUpdatesOnJoinUpgrade, to: acloudapi.NodePoolSecurityUpdatesOnJoinOff},
	}
	for _, tt := range tests {
		t.Run(string(tt.from)+" to "+string(tt.to), func(t *testing.T) {
			r := resourceNodepool()
			api := newFakeNodePoolAPI(t)
			api.securityUpdatesOnJoin = tt.from
			meta := api.meta()

			state := nodepoolState(t, "", 0)
			state.Attributes["security_updates_on_join"] = string(tt.from)
			diff, err := planNodepool(t, state, nodepoolConfig(map[string]interface{}{"security_updates_on_join": string(tt.to)}), meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil || diff.Empty() {
				t.Fatal("expected a diff")
			}
			if diff.RequiresNew() {
				t.Fatalf("expected an in-place update, got a replacement: %v", diff)
			}

			newState, diags := r.Apply(context.Background(), state, diff, meta)
			if diags.HasError() {
				t.Fatalf("unexpected apply error: %v", diags)
			}
			if len(api.updateBodies) != 1 {
				t.Fatalf("expected 1 update request, got %d", len(api.updateBodies))
			}
			assertJSONKey(t, api.updateBodies[0], "securityUpdatesOnJoin", `"`+string(tt.to)+`"`)
			if got := newState.Attributes["security_updates_on_join"]; got != string(tt.to) {
				t.Fatalf("security_updates_on_join in state after update = %q, want %q", got, tt.to)
			}
		})
	}
}

func TestResourceNodepoolRebootSchema(t *testing.T) {
	for name, wantType := range map[string]schema.ValueType{"enable_node_reboots": schema.TypeBool, "node_reboot_strategy": schema.TypeString} {
		s := resourceNodepool().Schema[name]
		if s == nil {
			t.Fatalf("%s is missing from the acloud_nodepool resource schema", name)
		}
		if s.Type != wantType || !s.Optional || !s.Computed || s.ForceNew || s.Default != nil {
			t.Fatalf("%s must be an optional, computed, in-place updatable attribute without default, got %+v", name, s)
		}

		ds := dataSourceNodepool().Schema[name]
		if ds == nil {
			t.Fatalf("%s is missing from the acloud_nodepool data source schema", name)
		}
		if ds.Type != wantType || !ds.Computed || ds.Optional || ds.Required {
			t.Fatalf("data source %s must be computed, got %+v", name, ds)
		}
	}
}

func TestResourceNodepoolRebootStrategyValidation(t *testing.T) {
	for _, value := range []string{"", "kured", "INPLACE"} {
		t.Run(fmt.Sprintf("invalid %q", value), func(t *testing.T) {
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(map[string]interface{}{"node_reboot_strategy": value})))
			if !diags.HasError() {
				t.Fatalf("expected %q to be rejected", value)
			}
			if got := fmt.Sprint(diags); !strings.Contains(got, "node_reboot_strategy") {
				t.Fatalf("expected an error about node_reboot_strategy, got %v", got)
			}
		})
	}

	for _, value := range []string{"KURED", "REPLACE"} {
		t.Run("valid "+value, func(t *testing.T) {
			diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(nodepoolConfig(map[string]interface{}{"node_reboot_strategy": value})))
			if diags.HasError() {
				t.Fatalf("expected %q to be valid, got %v", value, diags)
			}
		})
	}
}

func TestResourceNodepoolCreateReboots(t *testing.T) {
	tests := []struct {
		name       string
		config     map[string]interface{}
		wantEnable string
		// wantStrategy is the expected JSON value; empty means the key must be left out.
		wantStrategy string
	}{
		{name: "not configured leaves the strategy out", config: nodepoolConfig(nil), wantEnable: "false"},
		{name: "only enabled leaves the strategy out", config: nodepoolConfig(map[string]interface{}{"enable_node_reboots": true}), wantEnable: "true"},
		{name: "enabled with REPLACE", config: nodepoolConfig(map[string]interface{}{"enable_node_reboots": true, "node_reboot_strategy": "REPLACE"}), wantEnable: "true", wantStrategy: `"REPLACE"`},
		{name: "disabled with KURED", config: nodepoolConfig(map[string]interface{}{"enable_node_reboots": false, "node_reboot_strategy": "KURED"}), wantEnable: "false", wantStrategy: `"KURED"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.nodeRebootStrategy = acloudapi.NodePoolRebootStrategyKured // the API's default for a new node pool
			d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, tt.config)

			if diags := resourceNodepoolCreate(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			if len(api.createBodies) != 1 {
				t.Fatalf("expected 1 create request, got %d", len(api.createBodies))
			}
			assertJSONKey(t, api.createBodies[0], "enableNodeReboots", tt.wantEnable)
			assertJSONKey(t, api.createBodies[0], "nodeRebootStrategy", tt.wantStrategy)
			if got := d.Get("enable_node_reboots").(bool); got != api.enableNodeReboots {
				t.Fatalf("enable_node_reboots in state after create = %t, want %t", got, api.enableNodeReboots)
			}
			if got := d.Get("node_reboot_strategy").(string); got != string(api.nodeRebootStrategy) {
				t.Fatalf("node_reboot_strategy in state after create = %q, want %q", got, api.nodeRebootStrategy)
			}
		})
	}
}

func TestResourceNodepoolReadReboots(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		strategy acloudapi.NodePoolRebootStrategy
	}{
		{name: "enabled with REPLACE", enabled: true, strategy: acloudapi.NodePoolRebootStrategyReplace},
		{name: "disabled with KURED", strategy: acloudapi.NodePoolRebootStrategyKured},
		{name: "API without the strategy", enabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.enableNodeReboots = tt.enabled
			api.nodeRebootStrategy = tt.strategy

			d := resourceNodepool().Data(nodepoolState(t, "", 0))
			if diags := resourceNodepoolRead(context.Background(), d, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			ds := schema.TestResourceDataRaw(t, dataSourceNodepool().Schema, map[string]interface{}{
				"name":        "workers",
				"environment": testEnvironment,
				"cluster":     testClusterSlug,
			})
			if diags := dataNodepoolRead(context.Background(), ds, api.meta()); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			for kind, data := range map[string]*schema.ResourceData{"resource": d, "data source": ds} {
				if got := data.Get("enable_node_reboots").(bool); got != tt.enabled {
					t.Fatalf("%s enable_node_reboots = %t, want %t", kind, got, tt.enabled)
				}
				if got := data.Get("node_reboot_strategy").(string); got != string(tt.strategy) {
					t.Fatalf("%s node_reboot_strategy = %q, want %q", kind, got, tt.strategy)
				}
			}
		})
	}
}

func TestResourceNodepoolUpdateReboots(t *testing.T) {
	tests := []struct {
		name string
		// enabled and strategy are on the API and in state.
		enabled    bool
		strategy   acloudapi.NodePoolRebootStrategy
		config     map[string]interface{}
		wantEnable string
		// wantStrategy is the expected JSON value; empty means the key must be left out.
		wantStrategy      string
		wantStateStrategy string
	}{
		{
			name:              "not configured keeps both",
			enabled:           true,
			strategy:          acloudapi.NodePoolRebootStrategyReplace,
			config:            nodepoolConfig(map[string]interface{}{"node_count": 2}),
			wantEnable:        "true",
			wantStateStrategy: "REPLACE",
		},
		{
			name:       "not configured keeps reboots on with an API without the strategy",
			enabled:    true,
			config:     nodepoolConfig(map[string]interface{}{"node_count": 2}),
			wantEnable: "true",
		},
		{
			name:              "unchanged configured strategy is left out",
			enabled:           true,
			strategy:          acloudapi.NodePoolRebootStrategyReplace,
			config:            nodepoolConfig(map[string]interface{}{"enable_node_reboots": true, "node_reboot_strategy": "REPLACE", "node_count": 2}),
			wantEnable:        "true",
			wantStateStrategy: "REPLACE",
		},
		{
			name:              "enable with another strategy",
			strategy:          acloudapi.NodePoolRebootStrategyKured,
			config:            nodepoolConfig(map[string]interface{}{"enable_node_reboots": true, "node_reboot_strategy": "REPLACE"}),
			wantEnable:        "true",
			wantStrategy:      `"REPLACE"`,
			wantStateStrategy: "REPLACE",
		},
		{
			name:              "disable keeps the strategy",
			enabled:           true,
			strategy:          acloudapi.NodePoolRebootStrategyReplace,
			config:            nodepoolConfig(map[string]interface{}{"enable_node_reboots": false}),
			wantEnable:        "false",
			wantStateStrategy: "REPLACE",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := resourceNodepool()
			api := newFakeNodePoolAPI(t)
			api.enableNodeReboots = tt.enabled
			api.nodeRebootStrategy = tt.strategy
			meta := api.meta()

			state := nodepoolState(t, "", 0)
			state.Attributes["enable_node_reboots"] = strconv.FormatBool(tt.enabled)
			state.Attributes["node_reboot_strategy"] = string(tt.strategy)
			diff, err := planNodepool(t, state, tt.config, meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil || diff.Empty() {
				t.Fatal("expected a diff")
			}
			if diff.RequiresNew() {
				t.Fatalf("expected an in-place update, got a replacement: %v", diff)
			}

			newState, diags := r.Apply(context.Background(), state, diff, meta)
			if diags.HasError() {
				t.Fatalf("unexpected apply error: %v", diags)
			}
			if len(api.updateBodies) != 1 {
				t.Fatalf("expected 1 update request, got %d", len(api.updateBodies))
			}
			assertJSONKey(t, api.updateBodies[0], "enableNodeReboots", tt.wantEnable)
			assertJSONKey(t, api.updateBodies[0], "nodeRebootStrategy", tt.wantStrategy)

			if got := newState.Attributes["enable_node_reboots"]; got != tt.wantEnable {
				t.Fatalf("enable_node_reboots in state after update = %q, want %q", got, tt.wantEnable)
			}
			if got := newState.Attributes["node_reboot_strategy"]; got != tt.wantStateStrategy {
				t.Fatalf("node_reboot_strategy in state after update = %q, want %q", got, tt.wantStateStrategy)
			}
		})
	}
}

func TestResourceNodepoolRebootsNotConfiguredDiff(t *testing.T) {
	tests := map[string]map[string]string{
		"enabled with REPLACE":       {"enable_node_reboots": "true", "node_reboot_strategy": "REPLACE"},
		"API without the strategy":   {"enable_node_reboots": "true", "node_reboot_strategy": ""},
		"state without the settings": {},
	}
	for name, attributes := range tests {
		t.Run(name, func(t *testing.T) {
			state := nodepoolState(t, "", 0)
			for attribute, value := range attributes {
				state.Attributes[attribute] = value
			}
			diff, err := planNodepool(t, state, nodepoolConfig(nil), nil)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil {
				return
			}
			for _, attribute := range []string{"enable_node_reboots", "node_reboot_strategy"} {
				if attr := diff.Attributes[attribute]; attr != nil && (attr.Old != attr.New || attr.NewComputed) {
					t.Fatalf("expected no diff for %s when it is not configured, got %#v", attribute, attr)
				}
			}
		})
	}
}

func readNodepoolState(t *testing.T, api *fakeNodePoolAPI, config map[string]interface{}) *terraform.InstanceState {
	t.Helper()
	d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, config)
	d.SetId(strconv.Itoa(testNodePoolID))
	if diags := resourceNodepoolRead(context.Background(), d, api.meta()); diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	return d.State()
}

func TestResourceNodepoolUpdateSendsAllSettings(t *testing.T) {
	tests := []struct {
		name string
		// fromAutoScaling starts with auto scaling between 2 and 6 nodes instead of 1 node.
		fromAutoScaling bool
		config          map[string]interface{}
		// want has the expected JSON values; empty means the key must be left out.
		want map[string]string
	}{
		{
			name:   "node count",
			config: nodepoolConfig(map[string]interface{}{"node_count": 3}),
			want:   map[string]string{"autoScaling": "false", "minSize": "3", "maxSize": "3"},
		},
		{
			name:   "auto scaling",
			config: nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 4}),
			want:   map[string]string{"autoScaling": "true", "minSize": "2", "maxSize": "4"},
		},
		{
			name:            "auto scaling to a node count",
			fromAutoScaling: true,
			config:          nodepoolConfig(map[string]interface{}{"node_count": 4}),
			want:            map[string]string{"autoScaling": "false", "minSize": "4", "maxSize": "4"},
		},
		{
			name:   "node auto replacement off",
			config: nodepoolConfig(map[string]interface{}{"node_auto_replacement": false}),
			want:   map[string]string{"enableNodeAutoReplacement": "false"},
		},
		{
			name:   "upgrade strategy",
			config: nodepoolConfig(map[string]interface{}{"upgrade_strategy": "INPLACE"}),
			want:   map[string]string{"upgradeStrategy": `"INPLACE"`},
		},
		{
			name:   "unrelated change keeps the rest",
			config: nodepoolConfig(map[string]interface{}{"labels": map[string]interface{}{"role": "worker"}}),
			want:   map[string]string{"minSize": "1", "maxSize": "1", "enableNodeAutoReplacement": "true", "upgradeStrategy": ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			meta := api.meta()
			initial := nodepoolConfig(nil)
			if tt.fromAutoScaling {
				initial = nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 6})
				api.autoScaling, api.minSize, api.maxSize = true, 2, 6
			}
			state := readNodepoolState(t, api, initial)
			diff, err := planNodepool(t, state, tt.config, meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff == nil || diff.Empty() || diff.RequiresNew() {
				t.Fatalf("expected an in-place update, got %v", diff)
			}
			newState, diags := resourceNodepool().Apply(context.Background(), state, diff, meta)
			if diags.HasError() {
				t.Fatalf("unexpected apply error: %v", diags)
			}
			if len(api.updateBodies) != 1 {
				t.Fatalf("expected 1 update request, got %d", len(api.updateBodies))
			}
			assertJSONKey(t, api.updateBodies[0], "name", `"workers"`)
			for key, want := range tt.want {
				assertJSONKey(t, api.updateBodies[0], key, want)
			}

			diff, err = planNodepool(t, newState, tt.config, meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff != nil && !diff.Empty() {
				t.Fatalf("expected no diff after the update, got %v", diff)
			}
		})
	}
}

func TestResourceNodepoolSizeDiff(t *testing.T) {
	tests := []struct {
		name        string
		autoScaling bool
		minSize     int
		maxSize     int
		config      map[string]interface{}
		wantDiff    string
	}{
		{name: "node count", minSize: 3, maxSize: 3, config: nodepoolConfig(map[string]interface{}{"node_count": 3})},
		{name: "auto scaling", autoScaling: true, minSize: 2, maxSize: 4, config: nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 4})},
		{name: "node count changed elsewhere", minSize: 5, maxSize: 5, config: nodepoolConfig(map[string]interface{}{"node_count": 3}), wantDiff: "node_count"},
		{name: "max size changed elsewhere", autoScaling: true, minSize: 2, maxSize: 9, config: nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 4}), wantDiff: "max_size"},
		{name: "auto scaling without a node count", autoScaling: true, minSize: 2, maxSize: 4, config: nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 4, "node_count": 1})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.autoScaling, api.minSize, api.maxSize = tt.autoScaling, tt.minSize, tt.maxSize
			diff, err := planNodepool(t, readNodepoolState(t, api, tt.config), tt.config, api.meta())
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if tt.wantDiff == "" {
				if diff != nil && !diff.Empty() {
					t.Fatalf("expected no diff, got %v", diff)
				}
				return
			}
			if diff == nil || len(diff.Attributes) != 1 || diff.Attributes[tt.wantDiff] == nil {
				t.Fatalf("expected only a diff for %s, got %v", tt.wantDiff, diff)
			}
		})
	}
}

func TestResourceNodepoolAutoScalingOffShowsNodeCount(t *testing.T) {
	api := newFakeNodePoolAPI(t)
	api.autoScaling, api.minSize, api.maxSize = true, 2, 6
	state := readNodepoolState(t, api, nodepoolConfig(map[string]interface{}{"auto_scaling": true, "min_size": 2, "max_size": 6}))
	diff, err := planNodepool(t, state, nodepoolConfig(nil), api.meta())
	if err != nil {
		t.Fatalf("unexpected plan error: %v", err)
	}
	if diff == nil || diff.Attributes["node_count"] == nil {
		t.Fatalf("expected the plan to show the new node count, got %v", diff)
	}
	if got := diff.Attributes["node_count"]; got.Old != "2" || got.New != "1" {
		t.Fatalf("node_count diff = %q -> %q, want 2 -> 1", got.Old, got.New)
	}
}

func TestResourceNodepoolNameValidation(t *testing.T) {
	for name, valid := range map[string]bool{
		"workers":                    true,
		"Workers-2":                  true,
		"w":                          true,
		"a234567890123456789012345":  true,
		"a2345678901234567890123456": false,
		"workers_new":                false,
		"-workers":                   false,
		"workers-":                   false,
	} {
		t.Run(name, func(t *testing.T) {
			config := nodepoolConfig(map[string]interface{}{"name": name})
			if _, err := planNodepool(t, &terraform.InstanceState{}, config, nil); (err == nil) != valid {
				t.Fatalf("new node pool %q: valid = %t, got %v", name, valid, err)
			}
			state := nodepoolState(t, acloudapi.NodePoolBootDiskSourceVolume, 0)
			state.Attributes["name"] = "old name"
			if _, err := planNodepool(t, state, config, nil); (err == nil) != valid {
				t.Fatalf("rename to %q: valid = %t, got %v", name, valid, err)
			}
			state.Attributes["name"] = name
			if _, err := planNodepool(t, state, config, nil); err != nil {
				t.Fatalf("expected the existing name %q to be accepted, got %v", name, err)
			}
			config["availability_zone"] = "eu-west-1a"
			if _, err := planNodepool(t, state, config, nil); (err == nil) != valid {
				t.Fatalf("replacement with name %q: valid = %t, got %v", name, valid, err)
			}
		})
	}
}

func TestResourceNodepoolEmptyNameIsRefused(t *testing.T) {
	config := nodepoolConfig(map[string]interface{}{"name": ""})
	if diags := Provider().ValidateResource("acloud_nodepool", terraform.NewResourceConfigRaw(config)); !diags.HasError() {
		t.Fatal("expected an empty name to be refused")
	}
}

func TestResourceNodepoolReplaceWithoutUpgradeStrategy(t *testing.T) {
	api := newFakeNodePoolAPI(t)
	config := nodepoolConfig(nil)
	state := readNodepoolState(t, api, config)
	delete(config, "upgrade_strategy")
	config["name"] = "renamed"
	diff, err := planNodepool(t, state, config, api.meta())
	if err != nil {
		t.Fatalf("unexpected plan error: %v", err)
	}
	if diff == nil || !diff.RequiresNew() {
		t.Fatalf("expected a replacement, got %v", diff)
	}

	d := schema.TestResourceDataRaw(t, resourceNodepool().Schema, config)
	if diags := resourceNodepoolCreate(context.Background(), d, api.meta()); diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	assertJSONKey(t, api.createBodies[0], "upgradeStrategy", "")
	if got := d.Get("upgrade_strategy").(string); got != string(api.upgradeStrategy) {
		t.Fatalf("upgrade_strategy in state after create = %q, want %q", got, api.upgradeStrategy)
	}
}

func TestResourceNodepoolUpgradeStrategyNotConfiguredDiff(t *testing.T) {
	api := newFakeNodePoolAPI(t)
	config := nodepoolConfig(nil)
	state := readNodepoolState(t, api, config)
	delete(config, "upgrade_strategy")
	diff, err := planNodepool(t, state, config, api.meta())
	if err != nil {
		t.Fatalf("unexpected plan error: %v", err)
	}
	if diff != nil && !diff.Empty() {
		t.Fatalf("expected no diff, got %v", diff)
	}
}

func TestResourceNodepoolRenameRequiresReplacement(t *testing.T) {
	api := newFakeNodePoolAPI(t)
	state := readNodepoolState(t, api, nodepoolConfig(nil))
	diff, err := planNodepool(t, state, nodepoolConfig(map[string]interface{}{"name": "renamed"}), api.meta())
	if err != nil {
		t.Fatalf("unexpected plan error: %v", err)
	}
	if diff == nil || !diff.RequiresNew() {
		t.Fatalf("expected a replacement, got %v", diff)
	}
}

func TestResourceNodepoolImport(t *testing.T) {
	clusterID := testEnvironment + "/" + testClusterSlug + "/" + strconv.Itoa(testNodePoolID)
	for name, tt := range map[string]struct {
		id     string
		config map[string]interface{}
	}{
		"organisation of the provider": {id: clusterID},
		"organisation in the ID":       {id: testOrg + "/" + clusterID, config: map[string]interface{}{"organisation": testOrg}},
	} {
		t.Run(name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.minSize, api.maxSize = 3, 3
			api.taints = []acloudapi.NodeTaint{{Key: "dedicated", Value: "orders", Effect: "NoSchedule"}}
			meta := api.meta()
			if tt.config != nil {
				meta.Organisation = ""
			}

			d := resourceNodepool().Data(&terraform.InstanceState{ID: tt.id})
			imported, err := resourceNodepool().Importer.StateContext(context.Background(), d, meta)
			if err != nil {
				t.Fatalf("unexpected import error: %v", err)
			}
			state, diags := resourceNodepool().RefreshWithoutUpgrade(context.Background(), imported[0].State(), meta)
			if diags.HasError() {
				t.Fatalf("unexpected read error: %v", diags)
			}
			if state.ID != strconv.Itoa(testNodePoolID) {
				t.Fatalf("ID after import = %q, want %d", state.ID, testNodePoolID)
			}

			config := nodepoolConfig(tt.config)
			config["node_count"] = 3
			config["taints"] = []interface{}{map[string]interface{}{"key": "dedicated", "value": "orders", "effect": "NoSchedule"}}
			// nodepoolRawConfig can not convert taints.
			state.RawConfig = nodepoolRawConfig(t, nodepoolConfig(tt.config))
			diff, err := resourceNodepool().Diff(context.Background(), state, terraform.NewResourceConfigRaw(config), meta)
			if err != nil {
				t.Fatalf("unexpected plan error: %v", err)
			}
			if diff != nil && !diff.Empty() {
				t.Fatalf("expected no diff after import, got %v", diff)
			}
		})
	}

	for _, id := range []string{"7", "cluster/7", "environment//7", "/environment/cluster/7", "environment/cluster/workers", "a/b/c/d/7"} {
		t.Run("invalid "+id, func(t *testing.T) {
			d := resourceNodepool().Data(&terraform.InstanceState{ID: id})
			if _, err := resourceNodepool().Importer.StateContext(context.Background(), d, nil); err == nil {
				t.Fatalf("expected import ID %q to be refused", id)
			}
		})
	}
}

func TestDataSourceNodepoolSelectsByName(t *testing.T) {
	for name, tt := range map[string]struct {
		extra   []acloudapi.NodePool
		wantErr string
	}{
		"another node pool":  {extra: []acloudapi.NodePool{{ID: 8, Name: "database"}}},
		"two with this name": {extra: []acloudapi.NodePool{{ID: 8, Name: "workers"}}, wantErr: "found 2"},
	} {
		t.Run(name, func(t *testing.T) {
			api := newFakeNodePoolAPI(t)
			api.extraNodePools = tt.extra
			d := schema.TestResourceDataRaw(t, dataSourceNodepool().Schema, map[string]interface{}{
				"name":        "workers",
				"environment": testEnvironment,
				"cluster":     testClusterSlug,
			})
			diags := dataNodepoolRead(context.Background(), d, api.meta())
			if tt.wantErr != "" {
				if got := fmt.Sprint(diags); !strings.Contains(got, tt.wantErr) {
					t.Fatalf("expected an error with %q, got %v", tt.wantErr, got)
				}
				return
			}
			if diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			if d.Id() != strconv.Itoa(testNodePoolID) || d.Get("identity").(string) != "nodepool-uuid" {
				t.Fatalf("unexpected node pool: id %q, identity %q", d.Id(), d.Get("identity"))
			}
		})
	}
}

func assertJSONKey(t *testing.T, body map[string]json.RawMessage, key, want string) {
	t.Helper()
	raw, sent := body[key]
	switch {
	case want == "" && sent:
		t.Fatalf("request contains %s %s, want it left out", key, raw)
	case want != "" && !sent:
		t.Fatalf("request does not contain %s, want %s", key, want)
	case want != "" && string(raw) != want:
		t.Fatalf("%s in request = %s, want %s", key, raw, want)
	}
}
