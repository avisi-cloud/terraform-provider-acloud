package acloud

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"

	"github.com/avisi-cloud/go-client/pkg/acloudapi"
)

type ClusterState string

const (
	ClusterStateRunning ClusterState = "running"
	ClusterStateStopped ClusterState = "stopped"
)

func resourceCluster() *schema.Resource {
	return &schema.Resource{
		Description:   "Create an Avisi Cloud Kubernetes cluster within an environment",
		CreateContext: resourceClusterCreate,
		ReadContext:   resourceClusterRead,
		UpdateContext: resourceClusterUpdate,
		DeleteContext: resourceClusterDelete,
		CustomizeDiff: customizeClusterAddonsDiff,
		Schema: map[string]*schema.Schema{
			"id": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The Cluster UUID Identity as Terraform identifier",
			},
			"name": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Name of the Cluster",
			},
			"organisation": {
				Type:        schema.TypeString,
				Optional:    true,
				ForceNew:    true,
				Description: "Slug of the Organisation of the Cluster. Can only be set on cluster creation.",
			},
			"environment": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Slug of the Environment of the Cluster. Can only be set on cluster creation.",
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
			"description": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Description of the Cluster",
			},
			"slug": {
				Type:        schema.TypeString,
				Description: "Slug of the Cluster, set by the API.",
				Computed:    true,
			},
			"cni": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "CNI plugin for Kubernetes: `cilium`, `calico` or `custom`. A new cluster uses `cilium` when the attribute is not set. Can only be set on cluster creation.",
				// The API returns the value in uppercase.
				DiffSuppressFunc: func(_, oldValue, newValue string, _ *schema.ResourceData) bool {
					return strings.EqualFold(oldValue, newValue)
				},
			},
			"type": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  clusterTypeDescription + " When not set on creation, the cluster gets the type of its environment. Removing the attribute keeps the current type.",
				ValidateFunc: validation.StringInSlice(clusterTypeValues(), false),
			},
			"cloud_provider": {
				Type:        schema.TypeString,
				Description: "Slug of the cloud provider of the cloud account, for example `aws`.",
				Computed:    true,
			},
			"region": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Region of the Cloud Provider to deploy the Cluster in. Can only be set on cluster creation.",
			},
			"version": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "Avisi Cloud Kubernetes version of the Cluster",
			},
			"cloud_account_identity": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Identity of the Cloud Account used to deploy the Cluster. Can only be set on cluster creation.",
			},
			"update_channel": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Avisi Cloud Kubernetes Update Channel that the Cluster follows",
			},
			"addons": {
				Type:        schema.TypeSet,
				Optional:    true,
				Computed:    true,
				Description: "Add-ons to configure for the cluster",
				Elem: &schema.Resource{
					Schema: map[string]*schema.Schema{
						"name": {
							Type:        schema.TypeString,
							Required:    true,
							Description: "Name of the add-on",
						},
						"enabled": {
							Type:        schema.TypeBool,
							Required:    true,
							Description: "Whether the add-on is enabled",
						},
						"custom_values": {
							Type:        schema.TypeMap,
							Optional:    true,
							Description: "Custom values for the add-on. Values are stringified for the API and any keys are allowed.",
						},
					},
				},
			},
			"pod_security_standards_profile": {
				Type:        schema.TypeString,
				Optional:    true,
				Default:     "PRIVILEGED",
				Description: "Pod Security Standards used by default within the cluster",
			},
			"node_port_access": {
				Type:         schema.TypeString,
				Optional:     true,
				Default:      string(acloudapi.NodePortAccessInternal),
				Description:  nodePortAccessDescription + " Defaults to `internal`.",
				ValidateFunc: validation.StringInSlice(nodePortAccessValues(), false),
			},
			"delete_protection": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Is delete protection enabled on the cluster",
			},
			"enable_multi_availability_zones": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     true,
				ForceNew:    true,
				Description: "Enable multi availability zones for the cluster",
			},
			"enable_high_available_control_plane": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Enable Highly-Availability mode for the cluster's Kubernetes Control Plane",
			},
			"enable_private_cluster": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				ForceNew:    true,
				Description: "Enable NAT gateway for the cluster. Can only be set on cluster creation.",
			},
			"enable_network_encryption": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     true,
				Description: "Enable Network Encryption at the node level (if supported by the CNI).",
			},
			"enable_auto_upgrade": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Enable auto-upgrade for the cluster",
			},
			"status": {
				Type:        schema.TypeString,
				Description: "Current status of the Cluster, for example `running` or `stopped`.",
				Computed:    true,
			},
			"stopped": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Stops the Cluster if set to true. False by default",
				Deprecated:  "The 'stopped' attribute is deprecated and will be removed in a future release. Stopping clusters is no longer supported.",
			},
			"cluster_state_wait_seconds": {
				Type:        schema.TypeInt,
				Optional:    true,
				Default:     600,
				Description: "Time-out for waiting until the cluster reaches the desired state",
			},
			"maintenance_schedule_id": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "ID of the maintenance schedule to apply to the cluster. A new cluster uses the default schedule of the organisation when the attribute is not set. Removing the attribute keeps the current schedule.",
			},
			"reboot_maintenance_schedule_id": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  rebootMaintenanceScheduleDescription + " A new cluster uses the default reboot schedule of the organisation when the attribute is not set. Removing the attribute keeps the current schedule.",
				ValidateFunc: validation.IsUUID,
			},
		},
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
	}
}

const nodePortAccessDescription = "Where the NodePort range of the cluster nodes can be reached from. " +
	"`internal`: only from the internal network of the cluster. " +
	"`allowlist`: from the internal network and the IP addresses in the `ipWhitelist` of the cluster. " +
	"With an empty `ipWhitelist`, only the internal network is allowed; " +
	"this differs from API server access, where an empty `ipWhitelist` allows everyone. " +
	"`public`: from anywhere. " +
	"Applies to clusters whose nodes have public IP addresses."

const clusterTypeDescription = "Type of the cluster: `production`, `staging`, `test`, `development`, `demo` or `other`. " +
	"Changing the type of the environment, or moving the cluster to another environment, does not change the type of the cluster."

func clusterTypeValues() []string {
	values := make([]string, 0, len(acloudapi.AllClusterTypes))
	for _, clusterType := range acloudapi.AllClusterTypes {
		values = append(values, string(clusterType))
	}
	return values
}

func nodePortAccessValues() []string {
	values := make([]string, 0, len(acloudapi.AllNodePortAccess))
	for _, nodePortAccess := range acloudapi.AllNodePortAccess {
		values = append(values, string(nodePortAccess))
	}
	return values
}

func customizeClusterAddonsDiff(ctx context.Context, d *schema.ResourceDiff, m interface{}) error {
	rawAddons, ok := d.GetOk("addons")
	if !ok {
		return nil
	}

	merged := mergeClusterAddons(defaultClusterAddons(), expandClusterAddons(rawAddons.(*schema.Set).List()))
	return d.SetNew("addons", flattenClusterAddons(merged))
}

const rebootMaintenanceScheduleDescription = "ID of the maintenance schedule that sets when nodes may be rebooted or replaced. " +
	"All windows of the schedule must have the same start time and duration, and must end on the day they start."

func setClusterMaintenanceSchedules(d *schema.ResourceData, cluster acloudapi.Cluster) {
	d.Set("maintenance_schedule_id", maintenanceScheduleIdentity(cluster.MaintenanceSchedule))
	d.Set("reboot_maintenance_schedule_id", maintenanceScheduleIdentity(cluster.RebootMaintenanceSchedule))
}

func maintenanceScheduleIdentity(maintenanceSchedule *acloudapi.MaintenanceSchedule) string {
	if maintenanceSchedule == nil {
		return ""
	}
	return maintenanceSchedule.Identity
}

func resourceClusterCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client
	org, err := getOrganisation(provider, d)
	if err != nil {
		return diag.FromErr(err)
	}

	nodePortAccess, err := acloudapi.ParseNodePortAccess(d.Get("node_port_access").(string))
	if err != nil {
		return diag.FromErr(fmt.Errorf("cannot parse nodePortAccess: %w", err))
	}

	var clusterType acloudapi.ClusterType
	if value := d.Get("type").(string); value != "" {
		clusterType, err = acloudapi.ParseClusterType(value)
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse type: %w", err))
		}
	}

	createCluster := acloudapi.CreateCluster{
		Name:                         d.Get("name").(string),
		Description:                  d.Get("description").(string),
		Version:                      d.Get("version").(string),
		Region:                       d.Get("region").(string),
		CNI:                          d.Get("cni").(string),
		Type:                         clusterType,
		PodSecurityStandardsProfile:  d.Get("pod_security_standards_profile").(string),
		NodePortAccess:               nodePortAccess,
		EnableMultiAvailabilityZones: d.Get("enable_multi_availability_zones").(bool),
		EnableHighAvailability:       d.Get("enable_high_available_control_plane").(bool),
		EnableNATGateway:             d.Get("enable_private_cluster").(bool),
		EnableNetworkEncryption:      d.Get("enable_network_encryption").(bool),
		EnableAutoUpgrade:            d.Get("enable_auto_upgrade").(bool),
		CloudAccountIdentity:         d.Get("cloud_account_identity").(string),
		NodePools:                    []acloudapi.NodePools{},
		MaintenanceScheduleIdentity:  d.Get("maintenance_schedule_id").(string),
		UpdateChannel:                d.Get("update_channel").(string),

		RebootMaintenanceScheduleIdentity: d.Get("reboot_maintenance_schedule_id").(string),
	}

	addons := defaultClusterAddons()
	if rawAddons, ok := getClusterAddonsInput(d); ok {
		addons = mergeClusterAddons(addons, expandClusterAddons(rawAddons))
	}
	if len(addons) > 0 {
		createCluster.Addons = addons
	}

	env := getStringAttributeWithLegacyName(d, "environment", "environment_slug")

	cluster, err := client.CreateCluster(ctx, org, env, createCluster)

	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to create cluster: %w", err))
	}

	if cluster != nil {
		d.SetId(cluster.Identity)
		d.Set("slug", cluster.Slug)
		d.Set("cloud_provider", cluster.CloudProvider)
		d.Set("node_port_access", string(cluster.NodePortAccess))
		d.Set("type", string(cluster.Type))
		d.Set("cni", cluster.CNI)
		setClusterMaintenanceSchedules(d, *cluster)
		err := WaitUntilClusterHasStatus(ctx, d, m, org, *cluster, string(ClusterStateRunning))
		if err != nil {
			return diag.FromErr(fmt.Errorf("error while waiting for cluster: %w", err))
		}
		return nil
	}

	return resourceClusterRead(ctx, d, m)
}

func getStringAttributeWithLegacyName(d *schema.ResourceData, names ...string) string {
	defaultValue := ""
	for _, attributeName := range names {
		value := d.Get(attributeName)
		if value != nil && value != "" {
			defaultValue = value.(string)
		}
	}
	return defaultValue
}

func getClusterAddonsInput(d *schema.ResourceData) ([]interface{}, bool) {
	if rawAddons, ok := d.GetOk("addons"); ok {
		return rawAddons.(*schema.Set).List(), true
	}
	if rawAddons, ok := d.GetOk("addon"); ok {
		return rawAddons.(*schema.Set).List(), true
	}
	return nil, false
}

func setClusterAddonsState(d *schema.ResourceData, addons map[string]acloudapi.APIAddon) {
	flattened := flattenClusterAddons(addons)
	d.Set("addon", flattened)
	d.Set("addons", flattened)
}

func getOrganisation(provider ConfiguredProvider, d *schema.ResourceData) (string, error) {
	organisation := getStringAttributeWithLegacyName(d, "organisation", "organisation_slug")
	if organisation != "" {
		return organisation, nil
	}
	if provider.Organisation != "" {
		return provider.Organisation, nil
	}
	return "", errors.New("organisation is not set")
}

func resourceClusterRead(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client
	org, err := getOrganisation(provider, d)
	if err != nil {
		return diag.FromErr(err)
	}

	env := getStringAttributeWithLegacyName(d, "environment", "environment_slug")

	slug := d.Get("slug").(string)

	cluster, err := client.GetCluster(ctx, org, env, slug)
	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to find cluster in org %s and env %s: %w", org, env, err))
	}
	if cluster == nil {
		return diag.FromErr(fmt.Errorf("cluster was not found"))
	}

	d.SetId(cluster.Identity)
	d.Set("name", cluster.Name)
	d.Set("description", cluster.Description)
	d.Set("slug", cluster.Slug)
	d.Set("cloud_provider", cluster.CloudProvider)
	d.Set("cni", cluster.CNI)
	d.Set("type", string(cluster.Type))
	d.Set("region", cluster.Region)
	d.Set("version", cluster.Version)
	d.Set("update_channel", cluster.UpdateChannel)
	d.Set("pod_security_standards_profile", cluster.PodSecurityStandardsProfile)
	d.Set("node_port_access", string(cluster.NodePortAccess))
	d.Set("enable_multi_availability_zones", cluster.EnableMultiAvailAbilityZones)
	d.Set("enable_high_available_control_plane", cluster.HighlyAvailable)
	d.Set("enable_private_cluster", cluster.EnableNATGateway)
	d.Set("enable_network_encryption", cluster.EnableNetworkEncryption)
	d.Set("enable_auto_upgrade", cluster.AutoUpgrade)
	d.Set("status", cluster.Status)
	setClusterMaintenanceSchedules(d, *cluster)
	setClusterAddonsState(d, cluster.Addons)

	return nil
}

func resourceClusterUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client
	org, err := getOrganisation(provider, d)
	if err != nil {
		return diag.FromErr(err)
	}

	diags := resourceClusterRead(ctx, d, m)
	if diags != nil && diags.HasError() {
		return diags
	}

	env := getStringAttributeWithLegacyName(d, "environment", "environment_slug")
	slug := d.Get("slug").(string)

	stopped := d.Get("stopped").(bool)
	status := d.Get("status").(string)

	version := d.Get("version").(string)
	if d.HasChange("version") {
		_, newVal := d.GetChange("version")
		version = newVal.(string)
	}

	enableNetworkEncryption := d.Get("enable_network_encryption").(bool)
	if d.HasChange("enable_network_encryption") {
		_, newVal := d.GetChange("enable_network_encryption")
		enableNetworkEncryption = newVal.(bool)
	}

	enableHAControlPlane := d.Get("enable_high_available_control_plane").(bool)
	if d.HasChange("enable_high_available_control_plane") {
		_, newVal := d.GetChange("enable_high_available_control_plane")
		enableHAControlPlane = newVal.(bool)
	}

	pss := d.Get("pod_security_standards_profile").(string)
	if d.HasChange("pod_security_standards_profile") {
		_, newVal := d.GetChange("pod_security_standards_profile")
		pss = newVal.(string)
	}

	updateCluster := acloudapi.UpdateCluster{
		Version:                     &version,
		PodSecurityStandardsProfile: &pss,
		EnableNetworkEncryption:     &enableNetworkEncryption,
		EnableHighAvailability:      &enableHAControlPlane,
	}

	// Only send changed upgrade settings: the API removes the update channel when it is empty, and checks all upgrade
	// settings when it gets one of them.
	if d.HasChange("update_channel") {
		_, newVal := d.GetChange("update_channel")
		updateCluster.UpdateChannel = ToPtr(newVal.(string))
	}
	if d.HasChange("enable_auto_upgrade") {
		_, newVal := d.GetChange("enable_auto_upgrade")
		updateCluster.EnableAutoUpgrade = ToPtr(newVal.(bool))
	}
	if d.HasChange("maintenance_schedule_id") {
		_, newVal := d.GetChange("maintenance_schedule_id")
		updateCluster.MaintenanceScheduleIdentity = ToPtr(newVal.(string))
	}

	// PATCH semantics: leave nodePortAccess out unless it changed.
	if d.HasChange("node_port_access") {
		_, newVal := d.GetChange("node_port_access")
		nodePortAccess, err := acloudapi.ParseNodePortAccess(newVal.(string))
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse nodePortAccess: %w", err))
		}
		updateCluster.NodePortAccess = &nodePortAccess
	}

	if d.HasChange("type") {
		_, newVal := d.GetChange("type")
		clusterType, err := acloudapi.ParseClusterType(newVal.(string))
		if err != nil {
			return diag.FromErr(fmt.Errorf("cannot parse type: %w", err))
		}
		updateCluster.Type = &clusterType
	}

	if d.HasChange("reboot_maintenance_schedule_id") {
		_, newVal := d.GetChange("reboot_maintenance_schedule_id")
		updateCluster.RebootMaintenanceScheduleIdentity = ToPtr(newVal.(string))
	}

	if d.HasChange("addons") || d.HasChange("addon") {
		updateCluster.Addons = desiredClusterAddonsFromChange(d)
	}

	desiredStatus := "running"
	if stopped {
		desiredStatus = "stopped"
	}
	if desiredStatus != status {
		updateCluster.Status = getTransitionStatus(desiredStatus)
	}

	cluster, err := client.UpdateCluster(ctx, org, env, slug, updateCluster)

	if err != nil {
		return diag.FromErr(fmt.Errorf("failed to update cluster: %w", err))
	}
	if cluster != nil {
		err := WaitUntilClusterHasStatus(ctx, d, m, org, *cluster, desiredStatus)
		if err != nil {
			return diag.FromErr(fmt.Errorf("error while waiting for cluster: %w", err))
		}
	}
	return resourceClusterRead(ctx, d, m)
}

func resourceClusterDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	provider := getProvider(m)
	client := provider.Client
	org, err := getOrganisation(provider, d)
	if err != nil {
		return diag.FromErr(err)
	}

	env := getStringAttributeWithLegacyName(d, "environment", "environment_slug")
	slug := d.Get("slug").(string)

	updateCluster := acloudapi.UpdateCluster{
		Status: ToPtr("deleting"),
	}

	error := client.DeleteCluster(ctx, org, env, slug, updateCluster)
	if error != nil {
		return diag.FromErr(fmt.Errorf("failed to delete cluster: %w", err))
	}

	d.SetId("")

	return nil
}

func getProvider(m interface{}) ConfiguredProvider {

	p, ok := m.(ConfiguredProvider)
	if !ok {
		panic("invalid configured provider")
	}

	return p
}

func getTransitionStatus(desiredStatus string) *string {
	if desiredStatus == string(ClusterStateRunning) {
		return ToPtr("starting")
	} else if desiredStatus == string(ClusterStateStopped) {
		return ToPtr("stopping")
	}
	return &desiredStatus
}

func desiredClusterAddonsFromChange(d *schema.ResourceData) map[string]acloudapi.APIAddon {
	if d.HasChange("addons") {
		_, newVal := d.GetChange("addons")
		return desiredClusterAddonsFromValue(newVal)
	}
	if d.HasChange("addon") {
		_, newVal := d.GetChange("addon")
		return desiredClusterAddonsFromValue(newVal)
	}
	return nil
}

func desiredClusterAddonsFromValue(raw interface{}) map[string]acloudapi.APIAddon {
	if raw == nil {
		return defaultClusterAddons()
	}
	set, ok := raw.(*schema.Set)
	if !ok || set == nil {
		return defaultClusterAddons()
	}
	return mergeClusterAddons(defaultClusterAddons(), expandClusterAddons(set.List()))
}

func WaitUntilClusterHasStatus(ctx context.Context, d *schema.ResourceData, m interface{}, org string, cluster acloudapi.Cluster, desiredStatus string) error {
	provider := getProvider(m)
	client := provider.Client

	if cluster.Status == desiredStatus {
		return nil
	}

	clusterStateWaitSeconds := d.Get("cluster_state_wait_seconds").(int)

	return eventually(ctx, func(ctx context.Context) error {
		c, err := client.GetCluster(ctx, org, cluster.EnvironmentSlug, cluster.Slug)
		if err != nil {
			return err
		}

		if c.Status != desiredStatus {
			return fmt.Errorf("cluster has not reached status, current status: %s", c.Status)
		}
		return nil
	}, time.Duration(clusterStateWaitSeconds)*time.Second)
}

func eventually(ctx context.Context, f func(ctx context.Context) error, timeout time.Duration) error {
	withTimeout, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		select {
		case <-withTimeout.Done():
			return withTimeout.Err()
		case <-time.After(10 * time.Second):
			err := f(withTimeout)
			if err != nil {
				// TODO: break on unrecoverable errors, such as 401's
				continue
			}
			withTimeout.Done()
			return nil
		}
	}
}
