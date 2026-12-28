package acloud

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/customdiff"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	"golang.org/x/exp/slices"

	"github.com/avisi-cloud/go-client/pkg/acloudapi"
)

func resourceNodepool() *schema.Resource {
	return &schema.Resource{
		Description:   "Create a node pool for a cluster",
		CreateContext: resourceNodepoolCreate,
		ReadContext:   resourceNodepoolRead,
		UpdateContext: resourceNodepoolUpdate,
		DeleteContext: resourceNodepoolDelete,
		CustomizeDiff: customdiff.All(
			customdiff.ValidateChange("name", validateNodepoolNameChange),
			customizeNodepoolBootDiskDiff,
		),
		Schema: map[string]*schema.Schema{
			"id": {
				Type:     schema.TypeString,
				Computed: true,
			},
			"identity": {
				Type:        schema.TypeString,
				Description: "Identity (UUID) of the Node Pool.",
				Computed:    true,
			},
			"organisation": {
				Type:        schema.TypeString,
				Optional:    true,
				ForceNew:    true,
				Description: "Slug of the Organisation. Can only be set on creation.",
			},
			"environment": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Slug of the Environment. Can only be set on creation.",
			},
			"cluster": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Slug of the Cluster. Can only be set on creation.",
			},
			"organisation_slug": {
				Type:        schema.TypeString,
				Description: "Deprecated: use `organisation` instead.",
				Deprecated:  "replaced by organisation",
				Optional:    true,
				Default:     nil,
			},
			"environment_slug": {
				Type:        schema.TypeString,
				Description: "Deprecated: use `environment` instead.",
				Deprecated:  "replaced by environment",
				Optional:    true,
				Default:     nil,
			},
			"cluster_slug": {
				Type:        schema.TypeString,
				Description: "Deprecated: use `cluster` instead.",
				Deprecated:  "replaced by cluster",
				Optional:    true,
				Default:     nil,
			},
			"name": {
				Type:         schema.TypeString,
				Required:     true,
				ForceNew:     true,
				Description:  "Name of the Node Pool. Can only be set on creation.",
				ValidateFunc: validation.StringIsNotEmpty,
			},
			"availability_zone": {
				Type:        schema.TypeString,
				Optional:    true,
				ForceNew:    true,
				Description: "Availability Zone in which the nodes will be provisioned. Can only be set on creation.",
			},
			"node_size": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "Type of machines in the Node Pool",
			},
			"node_count": {
				Type:             schema.TypeInt,
				Optional:         true,
				Default:          1,
				Description:      "Number of nodes in the Node Pool. Used when auto_scaling is set to `false`. Set it to `0` for a Bring Your Own Node cluster.",
				DiffSuppressFunc: suppressWithAutoScaling,
			},
			"auto_scaling": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Enables auto scaling of the Node Pool when set to `true`",
			},
			"min_size": {
				Type:             schema.TypeInt,
				Optional:         true,
				Default:          1,
				Description:      "Minimum amount of nodes in the Node Pool. Used when auto_scaling is set to `true`.",
				DiffSuppressFunc: suppressWithoutAutoScaling,
			},
			"max_size": {
				Type:             schema.TypeInt,
				Optional:         true,
				Default:          1,
				Description:      "Maximum amount of nodes in the Node Pool. Used when auto_scaling is set to `true`.",
				DiffSuppressFunc: suppressWithoutAutoScaling,
			},
			"node_auto_replacement": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     true,
				Description: "Auto healing for nodes within this node pool. Set it to `false` for a Bring Your Own Node cluster.",
			},
			"upgrade_strategy": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "Specify the upgrade strategy for nodes in this pool. When not set, a new Node Pool uses the default of the API, and removing the attribute keeps the current value.",
				ValidateFunc: validation.StringInSlice([]string{
					string(acloudapi.NodePoolUpgradeStrategyReplace),
					string(acloudapi.NodePoolUpgradeStrategyInPlace),
					string(acloudapi.NodePoolUpgradeStrategyInPlaceWithoutDrain),
					string(acloudapi.NodePoolUpgradeStrategyReplaceMinorInPlacePatch),
					string(acloudapi.NodePoolUpgradeStrategyReplaceMinorInPlacePatchNoDrain),
				}, false),
			},
			"security_updates_on_join": {
				Type:         schema.TypeString,
				Optional:     true,
				Default:      string(acloudapi.NodePoolSecurityUpdatesOnJoinOff),
				Description:  securityUpdatesOnJoinDescription,
				ValidateFunc: validation.StringInSlice(securityUpdatesOnJoinValues(), false),
			},
			"enable_node_reboots": {
				Type:        schema.TypeBool,
				Optional:    true,
				Computed:    true,
				Description: enableNodeRebootsDescription + " A new Node Pool has this off when the attribute is not set. Removing the attribute keeps the current value.",
			},
			"node_reboot_strategy": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  nodeRebootStrategyDescription + " A new Node Pool uses `KURED` when the attribute is not set. Removing the attribute keeps the current value.",
				ValidateFunc: validation.StringInSlice(nodeRebootStrategyValues(), false),
			},
			"boot_disk_source": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  bootDiskSourceDescription + " When not set, the cloud provider's base source is used, and removing the attribute keeps the current value.",
				ValidateFunc: validation.StringInSlice(bootDiskSourceValues(), false),
			},
			"volume_size": {
				Type:         schema.TypeInt,
				Optional:     true,
				Computed:     true,
				Description:  volumeSizeDescription + " Leave it out of a new node pool for the default size. Removing it later keeps the current size. To go back to the default size (50 on OpenStack, 60 on vSphere), set it to that size, apply, and then remove it. The API stores the default size as not set, so keeping the default size configured shows a diff on every plan. Can not be combined with `boot_disk_source = \"node-type-disk\"`.",
				ValidateFunc: validation.IntAtLeast(1),
			},
			"annotations": {
				Type:        schema.TypeMap,
				Optional:    true,
				Description: "Annotations to put on the nodes in the Node Pool",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"labels": {
				Type:        schema.TypeMap,
				Optional:    true,
				Description: "Labels to put on the nodes in the Node Pool",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"taints": {
				Type:        schema.TypeList,
				Optional:    true,
				Description: "Taints to put on the nodes in the Node Pool",
				Elem: &schema.Resource{
					Schema: map[string]*schema.Schema{
						"key": {
							Type:        schema.TypeString,
							Description: "Key of the taint.",
							Required:    true,
						},
						"value": {
							Type:        schema.TypeString,
							Description: "Value of the taint.",
							Required:    true,
						},
						"effect": {
							Type:        schema.TypeString,
							Description: "Effect of the taint: `NoSchedule`, `PreferNoSchedule` or `NoExecute`.",
							Required:    true,
						},
					},
				},
			},
		},
		Importer: &schema.ResourceImporter{
			StateContext: importNodepool,
		},
	}
}

func suppressWithAutoScaling(_, _, _ string, d *schema.ResourceData) bool {
	return d.Id() != "" && d.Get("auto_scaling").(bool)
}

func suppressWithoutAutoScaling(_, _, _ string, d *schema.ResourceData) bool {
	return d.Id() != "" && !d.Get("auto_scaling").(bool)
}

func importNodepool(_ context.Context, d *schema.ResourceData, _ interface{}) ([]*schema.ResourceData, error) {
	parts := strings.Split(d.Id(), "/")
	_, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || len(parts) < 3 || len(parts) > 4 || slices.Contains(parts, "") {
		return nil, fmt.Errorf("invalid import ID %q: use [organisation/]environment/cluster/node-pool-id, with the numeric ID of the node pool", d.Id())
	}
	if len(parts) == 4 {
		d.Set("organisation", parts[0])
		parts = parts[1:]
	}
	d.Set("environment", parts[0])
	d.Set("cluster", parts[1])
	d.SetId(parts[2])
	return []*schema.ResourceData{d}, nil
}

const enableNodeRebootsDescription = "Reboots or replaces nodes automatically when they need a reboot, depending on `node_reboot_strategy`. " +
	"With `auto_scaling`, this requires `security_updates_on_join` to be `INSTALL_AND_REBOOT` or `UPGRADE_AND_REBOOT`."

const nodeRebootStrategyDescription = "How nodes that need a reboot are handled. Only has an effect when `enable_node_reboots` is `true`. " +
	"`KURED` drains the node and reboots it in place. " +
	"`REPLACE` adds a new node first, then drains and deletes the old one, inside the windows of the cluster's reboot maintenance schedule. " +
	"`REPLACE` requires a reboot maintenance schedule on the cluster and a recent cluster version, and is not supported on bring-your-own-node clusters. " +
	"Set that schedule with `reboot_maintenance_schedule_id` on the `acloud_cluster` resource."

const bootDiskSourceDescription = "What new nodes boot from. " +
	"`volume`: a disk of `volume_size` GB, which is a separate volume on OpenStack and the disk of the node itself on vSphere. " +
	"`node-type-disk`: the disk that comes with the node type, without a separate volume. " +
	"`node-type-disk` is only supported on OpenStack, and only when the cloud provider of the cluster allows it. " +
	"Applies only to nodes created after the change."

const volumeSizeDescription = "Size in GB of the disk new nodes boot from, when `boot_disk_source` is `volume`. " +
	"This is a separate volume on OpenStack and the disk of the node itself on vSphere. " +
	"It reads as `0` when the node pool uses the default size of the cloud provider. A custom size is only supported on OpenStack and vSphere, and only when the cloud provider of the cluster allows it. " +
	"Applies only to nodes created after the change."

const securityUpdatesOnJoinDescription = "Which OS package updates a new node installs during bring-up, before it joins the cluster. " +
	"`OFF` installs nothing and is the default. " +
	"`INSTALL` installs only the security updates. " +
	"`INSTALL_AND_REBOOT` does the same as `INSTALL` and then reboots the node when the updates require it. " +
	"`UPGRADE` installs all pending package updates, including updates that are not security updates. " +
	"`UPGRADE_AND_REBOOT` does the same as `UPGRADE` and then reboots the node when the updates require it. " +
	"The setting applies only when a node first joins, not to in-place upgrades of existing nodes."

func securityUpdatesOnJoinValues() []string {
	values := make([]string, 0, len(acloudapi.AllNodePoolSecurityUpdatesOnJoin))
	for _, securityUpdatesOnJoin := range acloudapi.AllNodePoolSecurityUpdatesOnJoin {
		values = append(values, string(securityUpdatesOnJoin))
	}
	return values
}

func nodeRebootStrategyValues() []string {
	values := make([]string, 0, len(acloudapi.AllNodePoolRebootStrategies))
	for _, nodeRebootStrategy := range acloudapi.AllNodePoolRebootStrategies {
		values = append(values, string(nodeRebootStrategy))
	}
	return values
}

func bootDiskSourceValues() []string {
	values := make([]string, 0, len(acloudapi.AllNodePoolBootDiskSources))
	for _, bootDiskSource := range acloudapi.AllNodePoolBootDiskSources {
		values = append(values, string(bootDiskSource))
	}
	return values
}

var nodepoolNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,23}[A-Za-z0-9])?$`)

// validateNodepoolNameChange refuses an invalid name before a rename deletes the node pool. Existing node pools can have
// a name that the API no longer accepts, so an unchanged name is not checked. An unknown name is empty here.
func validateNodepoolNameChange(_ context.Context, oldName, newName, _ interface{}) error {
	name := newName.(string)
	if name == "" || name == oldName.(string) || nodepoolNamePattern.MatchString(name) {
		return nil
	}
	return fmt.Errorf("invalid node pool name %q: use at most 25 letters, digits and hyphens, starting and ending with a letter or digit", name)
}

// customizeNodepoolBootDiskDiff refuses a volume size with the node type disk, because the API would silently drop it.
func customizeNodepoolBootDiskDiff(ctx context.Context, d *schema.ResourceDiff, m interface{}) error {
	config := d.GetRawConfig()
	if config.IsNull() {
		return nil
	}
	bootDiskSource := config.GetAttr("boot_disk_source")
	volumeSizeConfigured := !config.GetAttr("volume_size").IsNull()
	if volumeSizeConfigured && bootDiskSource.IsKnown() && !bootDiskSource.IsNull() && bootDiskSource.AsString() == string(acloudapi.NodePoolBootDiskSourceNodeTypeDisk) {
		return fmt.Errorf("volume_size can not be used with boot_disk_source %q", acloudapi.NodePoolBootDiskSourceNodeTypeDisk)
	}
	// A new source without a configured size gets its size from the API, e.g. none for the node type disk.
	if d.Id() != "" && d.HasChange("boot_disk_source") && !volumeSizeConfigured {
		return d.SetNewComputed("volume_size")
	}
	return nil
}

func setNodepoolBootDisk(d *schema.ResourceData, nodePool acloudapi.NodePool) {
	d.Set("boot_disk_source", string(nodePool.BootDiskSource))
	volumeSize := 0
	if nodePool.VolumeSize != nil {
		volumeSize = *nodePool.VolumeSize
	}
	d.Set("volume_size", volumeSize)
}

// Without auto scaling, the API requires the minimum and maximum size to be equal.
func nodepoolSize(d *schema.ResourceData) (int, int) {
	if !d.Get("auto_scaling").(bool) {
		nodeCount := d.Get("node_count").(int)
		return nodeCount, nodeCount
	}
	return d.Get("min_size").(int), d.Get("max_size").(int)
}

func setNodepoolSize(d *schema.ResourceData, nodePool acloudapi.NodePool) {
	d.Set("auto_scaling", nodePool.AutoScaling)
	d.Set("min_size", nodePool.MinSize)
	d.Set("max_size", nodePool.MaxSize)
	// Also with auto scaling, so that turning it off shows the change of the size.
	d.Set("node_count", nodePool.MinSize)
}

func setNodepoolReboots(d *schema.ResourceData, nodePool acloudapi.NodePool) {
	d.Set("enable_node_reboots", nodePool.EnableNodeReboots)
	d.Set("node_reboot_strategy", string(nodePool.NodeRebootStrategy))
}

func resourceNodepoolCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client

	cluster, err := getClusterForNodePool(ctx, d, m)
	if err != nil {
		return diag.FromErr(fmt.Errorf("cluster was not found: %w", err))
	}

	minSize, maxSize := nodepoolSize(d)

	var upgradeStrategy acloudapi.NodePoolUpgradeStrategy
	if value := d.Get("upgrade_strategy").(string); value != "" {
		upgradeStrategy, err = acloudapi.ParseNodePoolUpgradeStrategy(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse upgradeStrategy: %w", err))
		}
	}

	securityUpdatesOnJoin, err := acloudapi.ParseNodePoolSecurityUpdatesOnJoin(d.Get("security_updates_on_join").(string))
	if err != nil {
		return diag.FromErr(fmt.Errorf("cannot parse securityUpdatesOnJoin: %w", err))
	}

	var nodeRebootStrategy acloudapi.NodePoolRebootStrategy
	if value := d.Get("node_reboot_strategy").(string); value != "" {
		nodeRebootStrategy, err = acloudapi.ParseNodePoolRebootStrategy(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse nodeRebootStrategy: %w", err))
		}
	}

	// Not configured is "" or 0 (the validation refuses both as values), and then left out: the API picks the defaults.
	var bootDiskSource acloudapi.NodePoolBootDiskSource
	if value := d.Get("boot_disk_source").(string); value != "" {
		bootDiskSource, err = acloudapi.ParseNodePoolBootDiskSource(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse bootDiskSource: %w", err))
		}
	}
	var volumeSize *int
	if size := d.Get("volume_size").(int); size != 0 {
		volumeSize = &size
	}

	createNodepool := acloudapi.CreateNodePool{
		Name:     d.Get("name").(string),
		NodeSize: d.Get("node_size").(string),
		// TODO: not yet supported by the API
		// NodeCount: nodeCount,
		AutoScaling:           d.Get("auto_scaling").(bool),
		MinSize:               minSize,
		MaxSize:               maxSize,
		AvailabilityZone:      d.Get("availability_zone").(string),
		Annotations:           castInterfaceMap(d.Get("annotations").(map[string]interface{})),
		Labels:                castInterfaceMap(d.Get("labels").(map[string]interface{})),
		Taints:                castNodeTaints(d.Get("taints").([]interface{})),
		NodeAutoReplacement:   d.Get("node_auto_replacement").(bool),
		UpgradeStrategy:       upgradeStrategy,
		SecurityUpdatesOnJoin: securityUpdatesOnJoin,
		EnableNodeReboots:     d.Get("enable_node_reboots").(bool),
		NodeRebootStrategy:    nodeRebootStrategy,
		BootDiskSource:        bootDiskSource,
		VolumeSize:            volumeSize,
	}

	nodePool, err := client.CreateNodePool(ctx, *cluster, createNodepool)

	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to create node pool: %w", err))
	}

	if nodePool != nil {
		d.SetId(strconv.Itoa(nodePool.ID))
		d.Set("upgrade_strategy", string(nodePool.UpgradeStrategy))
		setNodepoolReboots(d, *nodePool)
		setNodepoolBootDisk(d, *nodePool)
		return nil
	}

	return resourceNodepoolRead(ctx, d, m)
}

func castNodeTaints(taints []interface{}) []acloudapi.NodeTaint {

	result := []acloudapi.NodeTaint{}

	for _, taint := range taints {
		t := taint.(map[string]interface{})

		newTaint := acloudapi.NodeTaint{
			Key:    t["key"].(string),
			Value:  t["value"].(string),
			Effect: t["effect"].(string),
		}
		result = append(result, newTaint)
	}

	return result
}

func flattenNodeTaints(taints []acloudapi.NodeTaint) []interface{} {
	result := make([]interface{}, 0, len(taints))
	for _, taint := range taints {
		result = append(result, map[string]interface{}{
			"key":    taint.Key,
			"value":  taint.Value,
			"effect": taint.Effect,
		})
	}
	return result
}

func castInterfaceMap(original map[string]interface{}) map[string]string {
	result := make(map[string]string)

	for key, value := range original {
		if str, ok := value.(string); ok {
			result[key] = str
		}
	}

	return result
}

func getClusterForNodePool(ctx context.Context, d *schema.ResourceData, m interface{}) (*acloudapi.Cluster, error) {
	provider := getProvider(m)
	client := provider.Client
	org, err := getOrganisation(provider, d)
	if err != nil {
		return nil, err
	}

	env := getStringAttributeWithLegacyName(d, "environment", "environment_slug")
	cls := getStringAttributeWithLegacyName(d, "cluster", "cluster_slug")

	return client.GetCluster(ctx, org, env, cls)
}

func resourceNodepoolRead(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client

	cluster, err := getClusterForNodePool(ctx, d, m)
	if err != nil {
		return diag.FromErr(fmt.Errorf("cluster was not found: %w", err))
	}

	nodePools, err := client.GetNodePoolsByCluster(ctx, *cluster)

	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to find node pool: %w", err))
	}

	nodePoolID, _ := strconv.Atoi(d.Get("id").(string))

	idx := slices.IndexFunc(nodePools, func(pool acloudapi.NodePool) bool {
		return pool.ID == nodePoolID
	})

	if idx == -1 {
		return diag.FromErr(fmt.Errorf("nodepool was not found"))
	}

	nodePool := nodePools[idx]

	annotations := nodePool.Annotations
	if annotations == nil {
		annotations = map[string]string{}
	}
	labels := nodePool.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	d.SetId(strconv.Itoa(nodePool.ID))
	d.Set("identity", nodePool.Identity)
	d.Set("name", nodePool.Name)
	d.Set("node_size", nodePool.NodeSize)
	setNodepoolSize(d, nodePool)
	d.Set("availability_zone", nodePool.AvailabilityZone)
	d.Set("node_auto_replacement", nodePool.NodeAutoReplacement)
	d.Set("upgrade_strategy", string(nodePool.UpgradeStrategy))
	d.Set("annotations", annotations)
	d.Set("labels", labels)
	d.Set("taints", flattenNodeTaints(nodePool.Taints))
	d.Set("security_updates_on_join", string(nodePool.SecurityUpdatesOnJoin))
	setNodepoolReboots(d, nodePool)
	setNodepoolBootDisk(d, nodePool)
	return nil
}

func resourceNodepoolUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client

	cluster, err := getClusterForNodePool(ctx, d, m)
	if err != nil {
		return diag.FromErr(fmt.Errorf("cluster was not found: %w", err))
	}

	nodePoolID, _ := strconv.Atoi(d.Get("id").(string))

	securityUpdatesOnJoin, err := acloudapi.ParseNodePoolSecurityUpdatesOnJoin(d.Get("security_updates_on_join").(string))
	if err != nil {
		return diag.FromErr(fmt.Errorf("cannot parse securityUpdatesOnJoin: %w", err))
	}

	// Only send a changed strategy; left out, the API keeps the stored value.
	var upgradeStrategy acloudapi.NodePoolUpgradeStrategy
	if value := d.Get("upgrade_strategy").(string); d.HasChange("upgrade_strategy") && value != "" {
		upgradeStrategy, err = acloudapi.ParseNodePoolUpgradeStrategy(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse upgradeStrategy: %w", err))
		}
	}

	minSize, maxSize := nodepoolSize(d)

	// Only send a changed strategy; left out, the API keeps the stored value.
	var nodeRebootStrategy acloudapi.NodePoolRebootStrategy
	if value := d.Get("node_reboot_strategy").(string); d.HasChange("node_reboot_strategy") && value != "" {
		nodeRebootStrategy, err = acloudapi.ParseNodePoolRebootStrategy(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse nodeRebootStrategy: %w", err))
		}
	}

	// Only send a changed boot disk setting; left out, the API keeps the stored value. A size that is "known after apply" reads as 0.
	var bootDiskSource acloudapi.NodePoolBootDiskSource
	if value := d.Get("boot_disk_source").(string); d.HasChange("boot_disk_source") && value != "" {
		bootDiskSource, err = acloudapi.ParseNodePoolBootDiskSource(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse bootDiskSource: %w", err))
		}
	}
	var volumeSize *int
	if size := d.Get("volume_size").(int); d.HasChange("volume_size") && size != 0 {
		volumeSize = &size
	}

	// EnableNodeReboots is always sent, because the API turns node reboots off when it is left out. When it is not
	// configured, this is the current value from the state.
	updateNodepool := acloudapi.CreateNodePool{
		Name:                  d.Get("name").(string),
		NodeSize:              d.Get("node_size").(string),
		AutoScaling:           d.Get("auto_scaling").(bool),
		MinSize:               minSize,
		MaxSize:               maxSize,
		NodeAutoReplacement:   d.Get("node_auto_replacement").(bool),
		UpgradeStrategy:       upgradeStrategy,
		Annotations:           castInterfaceMap(d.Get("annotations").(map[string]interface{})),
		Labels:                castInterfaceMap(d.Get("labels").(map[string]interface{})),
		Taints:                castNodeTaints(d.Get("taints").([]interface{})),
		SecurityUpdatesOnJoin: securityUpdatesOnJoin,
		EnableNodeReboots:     d.Get("enable_node_reboots").(bool),
		NodeRebootStrategy:    nodeRebootStrategy,
		BootDiskSource:        bootDiskSource,
		VolumeSize:            volumeSize,
	}

	nodePool, err := client.UpdateNodePool(ctx, *cluster, nodePoolID, updateNodepool)

	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to update node pool: %w", err))
	}

	if nodePool != nil {
		d.Set("node_size", nodePool.NodeSize)
		setNodepoolSize(d, *nodePool)
		d.Set("node_auto_replacement", nodePool.NodeAutoReplacement)
		d.Set("upgrade_strategy", string(nodePool.UpgradeStrategy))
		d.Set("annotations", nodePool.Annotations)
		d.Set("labels", nodePool.Labels)
		d.Set("taints", flattenNodeTaints(nodePool.Taints))
		d.Set("security_updates_on_join", string(nodePool.SecurityUpdatesOnJoin))
		setNodepoolReboots(d, *nodePool)
		setNodepoolBootDisk(d, *nodePool)
		return nil
	}

	return resourceNodepoolRead(ctx, d, m)
}

func resourceNodepoolDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client

	cluster, err := getClusterForNodePool(ctx, d, m)
	if err != nil {
		return diag.FromErr(fmt.Errorf("cluster was not found: %w", err))
	}

	nodePoolID, _ := strconv.Atoi(d.Get("id").(string))

	err = client.DeleteNodePool(ctx, *cluster, nodePoolID)
	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to delete node pool: %w", err))
	}

	d.SetId("")

	return nil
}
