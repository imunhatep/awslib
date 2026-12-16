package ec2

import (
	"time"

	cfg "github.com/aws/aws-sdk-go-v2/service/configservice/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
)

func (r *Ec2Repository) ListInstancesAll() ([]Instance, error) {
	return r.ListInstancesByInput(&ec2.DescribeInstancesInput{})
}

func (r *Ec2Repository) ListInstancesByInput(query *ec2.DescribeInstancesInput) ([]Instance, error) {
	start := time.Now()
	var instances []Instance

	p := ec2.NewDescribeInstancesPaginator(r.ec2Client(), query)
	for p.HasMorePages() {
		metrics.AwsApiRequests.With(r.promLabels("DescribeInstances", cfg.ResourceTypeInstance)).Inc()

		resp, err := p.NextPage(r.ctx)
		if err != nil {
			// metrics
			metrics.AwsApiRequestErrors.With(r.promLabels("DescribeInstances", cfg.ResourceTypeInstance)).Inc()

			return instances, errors.New(err)
		}

		for _, reservations := range resp.Reservations {
			for _, v := range reservations.Instances {
				instance := NewInstance(r.client, v)
				instances = append(instances, instance)
			}
		}
	}

	metrics.AwsApiResourcesFetched.With(r.promLabels("DescribeInstances", cfg.ResourceTypeInstance)).Add(float64(len(instances)))

	metrics.AwsRepoCallDuration.With(r.promLabels("DescribeInstances", cfg.ResourceTypeInstance)).Observe(time.Since(start).Seconds())

	return instances, nil
}

func (r *Ec2Repository) GetInstanceTypes() ([]types.InstanceType, error) {
	start := time.Now()
	instanceTypes := []types.InstanceType{}

	paginator := ec2.NewDescribeInstanceTypesPaginator(r.ec2Client(), &ec2.DescribeInstanceTypesInput{})
	for paginator.HasMorePages() {
		metrics.AwsApiRequests.With(r.promLabels("DescribeInstanceTypes", cfg.ResourceTypeInstance)).Inc()

		resp, err := paginator.NextPage(r.ctx)
		if err != nil {
			metrics.AwsApiRequestErrors.With(r.promLabels("DescribeInstanceTypes", cfg.ResourceTypeInstance)).Inc()

			return instanceTypes, errors.New(err)
		}

		for _, v := range resp.InstanceTypes {
			instanceTypes = append(instanceTypes, v.InstanceType)
		}
	}

	metrics.AwsApiResourcesFetched.With(r.promLabels("DescribeInstanceTypes", cfg.ResourceTypeInstance)).Add(float64(len(instanceTypes)))

	metrics.AwsRepoCallDuration.With(r.promLabels("DescribeInstanceTypes", cfg.ResourceTypeInstance)).Observe(time.Since(start).Seconds())

	return instanceTypes, nil
}
