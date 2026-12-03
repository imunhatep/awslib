package ec2

import (
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// SpotPrice is one point of an instance type's Spot price history in one
// Availability Zone: the hourly price, in USD, that took effect at Timestamp and
// held until the next point for the same zone, instance type and product
// description.
//
// It is a published price, not something the account owns, so it does not
// implement service.ResourceInterface.
type SpotPrice struct {
	AvailabilityZone   string
	AvailabilityZoneId string
	InstanceType       types.InstanceType
	// ProductDescription is the operating system the price applies to, e.g.
	// "Linux/UNIX" or "Windows". Prices differ per description.
	ProductDescription string
	PricePerHour       float64
	Timestamp          time.Time
}

type spotPriceKey struct {
	zone               string
	instanceType       types.InstanceType
	productDescription string
}

func (p SpotPrice) key() spotPriceKey {
	return spotPriceKey{
		zone:               p.AvailabilityZone,
		instanceType:       p.InstanceType,
		productDescription: p.ProductDescription,
	}
}

// LatestSpotPrices keeps the newest point per Availability Zone, instance type and
// product description, which is the price in effect at the end of the history the
// points came from.
//
// DescribeSpotPriceHistory returns the price that was in effect at the start of the
// window as well as every change inside it, so a window ending now can yield
// several points per zone; only the last one is the current price.
func LatestSpotPrices(prices []SpotPrice) []SpotPrice {
	latest := make(map[spotPriceKey]SpotPrice, len(prices))
	for _, price := range prices {
		existing, ok := latest[price.key()]
		if !ok || price.Timestamp.After(existing.Timestamp) {
			latest[price.key()] = price
		}
	}

	out := make([]SpotPrice, 0, len(latest))
	for _, price := range latest {
		out = append(out, price)
	}

	sortSpotPrices(out)

	return out
}

// sortSpotPrices orders points by instance type, product description, zone and
// time, so a listing does not depend on the order AWS paged it in.
func sortSpotPrices(prices []SpotPrice) {
	sort.SliceStable(prices, func(i, j int) bool {
		a, b := prices[i], prices[j]

		switch {
		case a.InstanceType != b.InstanceType:
			return a.InstanceType < b.InstanceType
		case a.ProductDescription != b.ProductDescription:
			return a.ProductDescription < b.ProductDescription
		case a.AvailabilityZone != b.AvailabilityZone:
			return a.AvailabilityZone < b.AvailabilityZone
		default:
			return a.Timestamp.Before(b.Timestamp)
		}
	})
}
