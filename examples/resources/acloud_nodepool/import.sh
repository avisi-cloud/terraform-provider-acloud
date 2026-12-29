# Import a node pool by the slugs of its environment and cluster, and its ID. The acloud_nodepool data source returns the ID.
terraform import acloud_nodepool.workers production/orders/1001

# Put the organisation slug in front when the resource sets organisation.
terraform import acloud_nodepool.workers example-org/production/orders/1001
