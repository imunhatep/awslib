package ratelimit

// DefaultLimits returns the API request quotas AWS documents, as published
// (Config.Share is applied on top). Read from the AWS documentation on 2026-12-10;
// each service cites its page.
//
// Conventions:
//   - RPS is the documented sustained rate (bucket refill), Burst the bucket
//     capacity. Where a page gives only a rate, Burst is left zero (= the rate).
//   - Where a quota differs by region, the lowest documented value is used: a
//     limiter that is too strict in us-east-1 costs time, one that is too loose
//     elsewhere costs the account owner their quota.
//   - Where a page contradicts itself, the stricter value is used (ELBv2).
//   - Services listed with no limits publish none for the operations we call;
//     they are here for their Scope, and requests to them use Config.Fallback.
//
// The map is built fresh on every call, so a caller may modify the result.
func DefaultLimits() Table {
	return Table{
		// https://docs.aws.amazon.com/ec2/latest/devguide/ec2-api-throttling.html
		// Buckets are per API action. The unfiltered/unpaginated bucket of the large
		// Describe calls is used for them, because a paginated call without MaxResults
		// is billed against it.
		"EC2": {
			Read:  Limit{RPS: 20, Burst: 100}, // "Non-mutating actions | 100 | 20"
			Write: Limit{RPS: 5, Burst: 50},   // "Mutating actions | 50 | 5"
			Operations: map[string]Limit{
				"DescribeInstances":            {RPS: 10, Burst: 50},
				"DescribeInstanceStatus":       {RPS: 10, Burst: 50},
				"DescribeNetworkInterfaces":    {RPS: 10, Burst: 50},
				"DescribeSecurityGroups":       {RPS: 10, Burst: 50},
				"DescribeSnapshots":            {RPS: 10, Burst: 50},
				"DescribeSpotInstanceRequests": {RPS: 10, Burst: 50},
				"DescribeVolumes":              {RPS: 10, Burst: 50},
				"CreateTags":                   {RPS: 10, Burst: 100},
				"DeleteTags":                   {RPS: 10, Burst: 100},
				"DeleteVolume":                 {RPS: 5, Burst: 100},
			},
		},

		// https://docs.aws.amazon.com/elasticloadbalancing/latest/userguide/elb-api-throttling.html
		// The page's table says 200/50 for non-mutating calls, its text 40/10, and an
		// account-level bucket of 40/10 is shared by all ELB API actions.
		"Elastic Load Balancing v2": {
			Shared: &Limit{RPS: 10, Burst: 40},
		},

		// https://docs.aws.amazon.com/AmazonECS/latest/APIReference/request-throttling.html
		"ECS": {
			Operations: map[string]Limit{
				"ListClusters":     {RPS: 20, Burst: 50, Bucket: "cluster-read"},
				"DescribeClusters": {RPS: 20, Burst: 50, Bucket: "cluster-read"},
				"ListServices":     {RPS: 20, Burst: 100, Bucket: "service-read"},
				"DescribeServices": {RPS: 20, Burst: 100, Bucket: "service-read"},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/kms.html
		"KMS": {
			Operations: map[string]Limit{
				"ListKeys":         {RPS: 500},
				"ListAliases":      {RPS: 500},
				"DescribeKey":      {RPS: 2000},
				"ListResourceTags": {RPS: 2000},
			},
		},

		// https://docs.aws.amazon.com/lambda/latest/dg/gettingstarted-limits.html
		// "15 requests per second across all APIs" — one pool for every control-plane
		// call except Invoke, GetFunction and GetPolicy.
		"Lambda": {
			Read:  Limit{RPS: 15, Bucket: "control-plane"},
			Write: Limit{RPS: 15, Bucket: "control-plane"},
			Operations: map[string]Limit{
				"GetFunction": {RPS: 100},
				"GetPolicy":   {RPS: 15},
				"Invoke":      {Unlimited: true},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/sns.html
		// GetTopicAttributes is 3000 in us-east-1 down to 30 in the smaller regions.
		"SNS": {
			Operations: map[string]Limit{
				"ListTopics":          {RPS: 30},
				"ListTagsForResource": {RPS: 10},
				"GetTopicAttributes":  {RPS: 30},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/cw_region.html
		"CloudWatch": {
			Operations: map[string]Limit{
				"GetMetricData":       {RPS: 500},
				"ListMetrics":         {RPS: 25},
				"ListTagsForResource": {RPS: 10},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/cwl_region.html
		"CloudWatch Logs": {
			Operations: map[string]Limit{
				"DescribeLogGroups":   {RPS: 10},
				"ListTagsForResource": {RPS: 30},
				"ListTagsLogGroup":    {RPS: 5},
				"StartQuery":          {RPS: 10},
				"GetQueryResults":     {RPS: 10},
			},
		},

		// https://docs.aws.amazon.com/emr/latest/EMR-Serverless-UserGuide/endpoints-quotas.html
		// Every mutating API is 1/s burst 25.
		"EMR Serverless": {
			Write: Limit{RPS: 1, Burst: 25},
			Operations: map[string]Limit{
				"ListApplications":      {RPS: 10, Burst: 50},
				"GetApplication":        {RPS: 10, Burst: 50},
				"ListJobRuns":           {RPS: 1, Burst: 25},
				"GetJobRun":             {RPS: 10, Burst: 50},
				"GetDashboardForJobRun": {RPS: 1, Burst: 2},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/emr.html
		// A per-API bucket and an account bucket "for all EMR operations".
		"EMR": {
			Shared: &Limit{RPS: 50, Burst: 200},
			Operations: map[string]Limit{
				"ListClusters":    {RPS: 0.5, Burst: 20},
				"DescribeCluster": {RPS: 1, Burst: 10},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/athena.html
		// Rates and burst multipliers vary by region; the "other regions" values.
		"Athena": {
			Operations: map[string]Limit{
				"StartQueryExecution": {RPS: 20, Burst: 80},
				"GetQueryExecution":   {RPS: 100, Burst: 100},
				"GetQueryResults":     {RPS: 100, Burst: 200},
				"StopQueryExecution":  {RPS: 20, Burst: 80},
			},
		},

		// https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/rds-api-throttling.html
		// "one bucket for each AWS Region, shared by all Amazon RDS API actions"
		"RDS": {
			Shared: &Limit{RPS: 12, Burst: 300},
		},

		// https://docs.aws.amazon.com/tag-editor/latest/userguide/reference.html
		"Resource Groups Tagging API": {
			Operations: map[string]Limit{
				"GetResources":   {RPS: 15},
				"GetTagKeys":     {RPS: 5, Bucket: "tag-ops"},
				"GetTagValues":   {RPS: 5, Bucket: "tag-ops"},
				"TagResources":   {RPS: 5, Bucket: "tag-ops"},
				"UntagResources": {RPS: 5, Bucket: "tag-ops"},
			},
		},

		// https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/billing-limits.html
		"Pricing": {
			Read: Limit{RPS: 5, Burst: 10},
		},

		// https://docs.aws.amazon.com/general/latest/gr/servicequotas.html
		// https://docs.aws.amazon.com/servicequotas/latest/userguide/reference_limits.html
		"Service Quotas": {
			Shared: &Limit{RPS: 50},
			Operations: map[string]Limit{
				"GetServiceQuota":             {RPS: 5},
				"GetAWSDefaultServiceQuota":   {RPS: 5},
				"ListServiceQuotas":           {RPS: 10},
				"ListAWSDefaultServiceQuotas": {RPS: 10},
				"ListServices":                {RPS: 10},
				"RequestServiceQuotaIncrease": {RPS: 3},
			},
		},

		// https://docs.aws.amazon.com/organizations/latest/userguide/orgs_reference_limits.html
		"Organizations": {
			Scope: Global,
			Operations: map[string]Limit{
				"ListAccounts":                     {RPS: 8, Burst: 12},
				"ListAccountsForParent":            {RPS: 5, Burst: 7},
				"ListParents":                      {RPS: 5, Burst: 7},
				"ListOrganizationalUnitsForParent": {RPS: 5, Burst: 7},
				"ListChildren":                     {RPS: 6, Burst: 9},
				"ListTagsForResource":              {RPS: 10, Burst: 15},
				"DescribeAccount":                  {RPS: 20, Burst: 30},
				"DescribeOrganization":             {RPS: 2, Burst: 4},
				"ListRoots":                        {RPS: 2, Burst: 3},
				"DescribeOrganizationalUnit":       {RPS: 2, Burst: 3},
				"ListPolicies":                     {RPS: 5, Burst: 7},
				"ListPoliciesForTarget":            {RPS: 5, Burst: 7},
				"ListTargetsForPolicy":             {RPS: 5, Burst: 7},
				"TagResource":                      {RPS: 4, Burst: 5},
				"UntagResource":                    {RPS: 4, Burst: 5},
			},
		},

		// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_iam-quotas.html
		"STS": {
			Read:  Limit{RPS: 600, Bucket: "shared"},
			Write: Limit{RPS: 600, Bucket: "shared"},
			Operations: map[string]Limit{
				"GetScopedCredentials": {RPS: 200},
				"GetWebIdentityToken":  {RPS: 200},
			},
		},

		// https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/throttling-api-requests.html
		// Every request draws from the account bucket and from its per-action bucket.
		"Route 53": {
			Scope:  Global,
			Shared: &Limit{RPS: 10, Burst: 50},
			Read:   Limit{RPS: 10, Burst: 50},
			Write:  Limit{RPS: 10, Burst: 50},
			Operations: map[string]Limit{
				"CreateHealthCheck":               {RPS: 0.5, Burst: 50},
				"GetHealthCheckStatus":            {RPS: 1, Burst: 4},
				"GetHealthCheckLastFailureReason": {RPS: 1, Burst: 4},
				"CreateHostedZone":                {RPS: 2, Burst: 40},
				"CreateReusableDelegationSet":     {RPS: 2, Burst: 40},
				"DeleteHostedZone":                {RPS: 5, Burst: 40},
				"DeleteReusableDelegationSet":     {RPS: 5, Burst: 40},
				"DeleteHealthCheck":               {RPS: 3, Burst: 15},
				"UpdateHealthCheck":               {RPS: 5, Burst: 50},
				"AssociateVPCWithHostedZone":      {RPS: 5, Burst: 20},
				"DisassociateVPCFromHostedZone":   {RPS: 5, Burst: 10},
				"CreateTrafficPolicyInstance":     {RPS: 1, Burst: 1},
				"DeleteTrafficPolicyInstance":     {RPS: 1, Burst: 1},
				"UpdateTrafficPolicyInstance":     {RPS: 1, Burst: 1},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/ct.html
		// Every documented read is 10/s and every documented write 1/s, per API.
		"CloudTrail": {
			Read:  Limit{RPS: 10},
			Write: Limit{RPS: 1},
			Operations: map[string]Limit{
				"LookupEvents":  {RPS: 2},
				"StartQuery":    {RPS: 3},
				"CancelQuery":   {RPS: 3},
				"GenerateQuery": {RPS: 4.0 / 60, Burst: 1}, // 4 per minute
			},
		},

		// https://docs.aws.amazon.com/waf/latest/developerguide/limits.html
		"WAFV2": {
			Read:  Limit{RPS: 5}, // any individual Get or List action
			Write: Limit{RPS: 1}, // any individual Create, Put or Update action
			Operations: map[string]Limit{
				"ListResourcesForWebACL": {RPS: 1},
				"GetWebACLForResource":   {RPS: 1},
				"AssociateWebACL":        {RPS: 0.5, Burst: 1},
				"DisassociateWebACL":     {RPS: 0.5, Burst: 1},
				"GetDecryptedAPIKey":     {RPS: 0.5, Burst: 1},
			},
		},

		// https://docs.aws.amazon.com/general/latest/gr/asm.html
		"Secrets Manager": {
			Operations: map[string]Limit{
				"DescribeSecret":               {RPS: 40000},
				"GetSecretValue":               {RPS: 10000},
				"BatchGetSecretValue":          {RPS: 100},
				"ListSecrets":                  {RPS: 100},
				"TagResource":                  {RPS: 50, Bucket: "tagging"},
				"UntagResource":                {RPS: 50, Bucket: "tagging"},
				"DeleteSecret":                 {RPS: 50},
				"CreateSecret":                 {RPS: 50},
				"GetRandomPassword":            {RPS: 50},
				"ListSecretVersionIds":         {RPS: 50},
				"RestoreSecret":                {RPS: 50},
				"PutSecretValue":               {RPS: 50, Bucket: "write-value"},
				"UpdateSecret":                 {RPS: 50, Bucket: "write-value"},
				"UpdateSecretVersionStage":     {RPS: 50, Bucket: "write-value"},
				"RemoveRegionsFromReplication": {RPS: 50, Bucket: "write-value"},
				"ReplicateSecretToRegion":      {RPS: 50, Bucket: "write-value"},
				"StopReplicationToReplica":     {RPS: 50, Bucket: "write-value"},
				"RotateSecret":                 {RPS: 50, Bucket: "rotation"},
				"CancelRotateSecret":           {RPS: 50, Bucket: "rotation"},
				"GetResourcePolicy":            {RPS: 50, Bucket: "resource-policy"},
				"PutResourcePolicy":            {RPS: 50, Bucket: "resource-policy"},
				"DeleteResourcePolicy":         {RPS: 50, Bucket: "resource-policy"},
				"ValidateResourcePolicy":       {RPS: 50, Bucket: "resource-policy"},
			},
		},

		// Global services that publish no request rate for the operations we call
		// (IAM: reference_iam-quotas.html and gr/iam-service.html; CloudFront:
		// gr/cf_region.html; Health: gr/awshealth.html "no quotas"). Listed for their
		// Scope: one endpoint per account, so every region's client shares a bucket.
		"IAM":              {Scope: Global},
		"CloudFront":       {Scope: Global},
		"Route 53 Domains": {Scope: Global},
		"Health":           {Scope: Global},
		"Cost Explorer":    {Scope: Global},
		"savingsplans":     {Scope: Global},
	}
}
