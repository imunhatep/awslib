package ec2

import (
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cfg "github.com/aws/aws-sdk-go-v2/service/configservice/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
	"github.com/rs/zerolog/log"
)

// SpotPriceQuery narrows a Spot price lookup. An empty field does not filter.
type SpotPriceQuery struct {
	InstanceTypes []types.InstanceType
	// ProductDescriptions are operating systems as DescribeSpotPriceHistory spells
	// them: "Linux/UNIX", "Linux/UNIX (Amazon VPC)", "Windows", "Red Hat Enterprise
	// Linux", "SUSE Linux" and their "(Amazon VPC)" forms. Empty returns every
	// description, so each zone and instance type answers with several prices.
	ProductDescriptions []string
	// AvailabilityZone limits the lookup to one zone of the client's region, e.g.
	// "eu-west-1a". Empty covers every zone.
	AvailabilityZone string
}

func (q SpotPriceQuery) input(start, end time.Time) *ec2.DescribeSpotPriceHistoryInput {
	input := &ec2.DescribeSpotPriceHistoryInput{
		InstanceTypes:       q.InstanceTypes,
		ProductDescriptions: q.ProductDescriptions,
		StartTime:           aws.Time(start),
		EndTime:             aws.Time(end),
	}

	if q.AvailabilityZone != "" {
		input.AvailabilityZone = aws.String(q.AvailabilityZone)
	}

	return input
}

// The Spot methods are named Fetch* rather than Get*/List* so generate-cached does
// not wrap them: a Spot price is a live market value, and the cached repository
// would answer "what does it cost now" with a price up to a cache TTL old. A
// history window ending at time.Now() would also never hit, since the key hashes
// the timestamps, so every call would only add an entry.

// FetchCurrentSpotPrices returns the Spot price in effect now, one per Availability
// Zone, instance type and product description in the client's region.
//
// A window that starts and ends now is enough: DescribeSpotPriceHistory includes the
// last change before the start time, which is the price in effect at that time.
func (r *Ec2Repository) FetchCurrentSpotPrices(query SpotPriceQuery) ([]SpotPrice, error) {
	now := time.Now().UTC()

	prices, err := r.FetchSpotPriceHistoryByInput(query.input(now, now))
	if err != nil {
		return nil, err
	}

	return LatestSpotPrices(prices), nil
}

// FetchSpotPriceHistory returns every Spot price change between start and end, plus
// the price in effect at start, sorted by instance type, product description, zone
// and time. AWS keeps 90 days of history.
func (r *Ec2Repository) FetchSpotPriceHistory(query SpotPriceQuery, start, end time.Time) ([]SpotPrice, error) {
	if end.Before(start) {
		return nil, errors.Errorf("spot price history: end %s is before start %s",
			end.Format(time.RFC3339), start.Format(time.RFC3339))
	}

	prices, err := r.FetchSpotPriceHistoryByInput(query.input(start.UTC(), end.UTC()))
	if err != nil {
		return nil, err
	}

	sortSpotPrices(prices)

	return prices, nil
}

// FetchSpotPriceHistoryByInput runs a DescribeSpotPriceHistory query to completion.
//
// A point whose price does not parse is skipped with a warning rather than failing
// the query, as the pricing repository does with a malformed product.
func (r *Ec2Repository) FetchSpotPriceHistoryByInput(query *ec2.DescribeSpotPriceHistoryInput) ([]SpotPrice, error) {
	start := time.Now()
	var prices []SpotPrice

	p := ec2.NewDescribeSpotPriceHistoryPaginator(r.ec2Client(), query)
	for p.HasMorePages() {
		if metrics.AwsMetricsEnabled {
			metrics.AwsApiRequests.With(r.promLabels("DescribeSpotPriceHistory", cfg.ResourceTypeInstance)).Inc()
		}

		resp, err := p.NextPage(r.ctx)
		if err != nil {
			if metrics.AwsMetricsEnabled {
				metrics.AwsApiRequestErrors.With(r.promLabels("DescribeSpotPriceHistory", cfg.ResourceTypeInstance)).Inc()
			}

			return prices, errors.New(err)
		}

		for _, v := range resp.SpotPriceHistory {
			price, err := strconv.ParseFloat(aws.ToString(v.SpotPrice), 64)
			if err != nil {
				log.Warn().Err(err).
					Str("region", r.client.GetRegion().String()).
					Str("instanceType", string(v.InstanceType)).
					Str("availabilityZone", aws.ToString(v.AvailabilityZone)).
					Msg("[Ec2Repository.FetchSpotPriceHistoryByInput] skipping unparseable spot price")

				continue
			}

			prices = append(prices, SpotPrice{
				AvailabilityZone:   aws.ToString(v.AvailabilityZone),
				AvailabilityZoneId: aws.ToString(v.AvailabilityZoneId),
				InstanceType:       v.InstanceType,
				ProductDescription: string(v.ProductDescription),
				PricePerHour:       price,
				Timestamp:          aws.ToTime(v.Timestamp),
			})
		}
	}

	if metrics.AwsMetricsEnabled {
		metrics.AwsApiResourcesFetched.With(r.promLabels("DescribeSpotPriceHistory", cfg.ResourceTypeInstance)).Add(float64(len(prices)))
		metrics.AwsRepoCallDuration.With(r.promLabels("DescribeSpotPriceHistory", cfg.ResourceTypeInstance)).Observe(time.Since(start).Seconds())
	}

	return prices, nil
}
