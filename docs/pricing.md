# EC2 instance pricing

Two APIs answer "what does this instance type cost per hour", and they behave
differently:

- **On-demand** comes from the public price list, `service/pricing`
  (`pricing:GetProducts`). The region to price is a query filter.
- **Spot** comes from EC2's own market data, `service/ec2`
  (`ec2:DescribeSpotPriceHistory`). It is regional, priced per Availability Zone, and
  answered by the region of the client you hold.

Neither is a resource: nothing here implements `service.ResourceInterface` or goes
through `proxy.RepoProxy`. A broad `ReadOnlyAccess`-style policy covers both calls.

## On-demand

```go
repo := pricing.NewPricingRepository(ctx, client)

// One request for one type; use GetInstancePricingByRegion for more than a couple.
product, err := repo.GetInstancePricing("eu-west-1", ec2types.InstanceTypeM5Large)
if err != nil || product == nil {
    // product is nil when the region does not offer the type
}

perHour, ok := product.GetOnDemandPricePerHour() // ok=false: no on-demand term
```

The filters select Linux, no pre-installed software, shared tenancy. Compare that
against the `Linux/UNIX` Spot price, not against `Windows`.

**The Pricing API is served from only a few regions.** Each call is pinned to
`pricing.EndpointRegion(client region)`: `eu-*` → `eu-central-1`, `ap-*` → `ap-south-1`,
`cn-*` → `cn-northwest-1`, everything else → `us-east-1` (GovCloud and ISO are left
alone). The price list is the same from each endpoint, so any client can price any
region. Before the pin, a client in, say, `eu-west-1` failed every lookup.

## Spot

```go
repo := ec2.NewEc2Repository(ctx, client) // client region = region priced

current, err := repo.FetchCurrentSpotPrices(ec2.SpotPriceQuery{
    InstanceTypes:       []ec2types.InstanceType{ec2types.InstanceTypeM5Large},
    ProductDescriptions: []string{"Linux/UNIX"},
})
// one ec2.SpotPrice per zone: AvailabilityZone, PricePerHour (USD), Timestamp

history, err := repo.FetchSpotPriceHistory(query, time.Now().Add(-7*24*time.Hour), time.Now())
```

- **Always set `ProductDescriptions`.** Without it every zone and type answers once per
  operating system, and a Windows price looks like an expensive Linux one.
- **Current = a window that starts and ends now.** AWS includes the change in effect at
  the start of a window, so `FetchCurrentSpotPrices` sends `StartTime == EndTime == now`
  and keeps the newest point per zone, type and description (`ec2.LatestSpotPrices`).
- **History** returns that start-of-window point too, so the first point can be older
  than `start`; it is the price that was in effect when the window opened. AWS keeps
  90 days.
- **Not cached, on purpose.** The methods are named `Fetch*` so `generate-cached` does not
  wrap them: a Spot price is a live market value, and a window ending at `time.Now()`
  would never produce a cache hit anyway.
- A point whose price does not parse is skipped with a warning.

The discount is `1 - spot/on-demand` for the same type and operating system. Spot
prices say nothing about interruption frequency; that is not in any AWS API.
