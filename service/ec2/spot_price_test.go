package ec2

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	v3 "github.com/imunhatep/awslib/provider/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ec2NS = "http://ec2.amazonaws.com/doc/2016-11-15/"

type spotPoint struct {
	zone, instanceType, description, price, timestamp string
}

func (p spotPoint) xml() string {
	return fmt.Sprintf(`<item><availabilityZone>%s</availabilityZone><availabilityZoneId>euw1-az%s</availabilityZoneId><instanceType>%s</instanceType><productDescription>%s</productDescription><spotPrice>%s</spotPrice><timestamp>%s</timestamp></item>`,
		p.zone, p.zone[len(p.zone)-1:], p.instanceType, p.description, p.price, p.timestamp)
}

// newSpotStub serves DescribeSpotPriceHistory one page per element of pages and
// records the form of every call.
func newSpotStub(t *testing.T, pages [][]spotPoint) (*Ec2Repository, *[]url.Values) {
	t.Helper()

	var (
		mu    sync.Mutex
		calls []url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.Equal(t, "DescribeSpotPriceHistory", r.PostForm.Get("Action"))

		mu.Lock()
		calls = append(calls, r.PostForm)
		page := len(calls) - 1
		mu.Unlock()

		var items strings.Builder
		for _, p := range pages[page] {
			items.WriteString(p.xml())
		}

		next := ""
		if page < len(pages)-1 {
			next = fmt.Sprintf("page-%d", page+1)
		}

		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<DescribeSpotPriceHistoryResponse xmlns="%s"><requestId>r</requestId><spotPriceHistorySet>%s</spotPriceHistorySet><nextToken>%s</nextToken></DescribeSpotPriceHistoryResponse>`,
			ec2NS, items.String(), next)
	}))
	t.Cleanup(srv.Close)

	client, err := v3.NewClientForAccount(context.Background(), "123456789012",
		config.WithRegion("eu-west-1"),
		config.WithBaseEndpoint(srv.URL),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("AKIATEST", "secret", "")),
		config.WithRetryMaxAttempts(1),
	)
	require.NoError(t, err)

	return NewEc2Repository(context.Background(), client), &calls
}

// The current price is the newest point per zone: a window ending now also carries
// the change that was in effect at its start, which must not be reported as a
// second current price.
func TestFetchCurrentSpotPricesKeepsNewestPerZone(t *testing.T) {
	repo, calls := newSpotStub(t, [][]spotPoint{
		{
			{"eu-west-1b", "m5.large", "Linux/UNIX", "0.041200", "2026-12-03T09:00:00.000Z"},
			{"eu-west-1a", "m5.large", "Linux/UNIX", "0.039000", "2026-12-02T08:00:00.000Z"},
		},
		{
			{"eu-west-1a", "m5.large", "Linux/UNIX", "0.038100", "2026-12-03T07:00:00.000Z"},
			{"eu-west-1a", "m5.large", "Linux/UNIX", "not-a-price", "2026-12-03T08:00:00.000Z"},
		},
	})

	prices, err := repo.FetchCurrentSpotPrices(SpotPriceQuery{
		InstanceTypes:       []types.InstanceType{types.InstanceTypeM5Large},
		ProductDescriptions: []string{"Linux/UNIX"},
		AvailabilityZone:    "eu-west-1a",
	})
	require.NoError(t, err)

	require.Len(t, *calls, 2, "every page is read")
	first := (*calls)[0]
	assert.Equal(t, "m5.large", first.Get("InstanceType.1"))
	assert.Equal(t, "Linux/UNIX", first.Get("ProductDescription.1"))
	assert.Equal(t, "eu-west-1a", first.Get("AvailabilityZone"))
	assert.Equal(t, first.Get("StartTime"), first.Get("EndTime"), "the current price is a window that starts and ends now")
	assert.Equal(t, "page-1", (*calls)[1].Get("NextToken"))

	require.Len(t, prices, 2, "one price per zone; the unparseable point is skipped")
	assert.Equal(t, SpotPrice{
		AvailabilityZone:   "eu-west-1a",
		AvailabilityZoneId: "euw1-aza",
		InstanceType:       types.InstanceTypeM5Large,
		ProductDescription: "Linux/UNIX",
		PricePerHour:       0.0381,
		Timestamp:          time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC),
	}, prices[0])
	assert.Equal(t, "eu-west-1b", prices[1].AvailabilityZone)
	assert.InDelta(t, 0.0412, prices[1].PricePerHour, 1e-9)
}

func TestFetchSpotPriceHistorySortsAndKeepsEveryPoint(t *testing.T) {
	repo, calls := newSpotStub(t, [][]spotPoint{{
		{"eu-west-1a", "m5.large", "Linux/UNIX", "0.038100", "2026-12-03T07:00:00.000Z"},
		{"eu-west-1a", "c5.large", "Linux/UNIX", "0.035000", "2026-12-01T07:00:00.000Z"},
		{"eu-west-1a", "m5.large", "Linux/UNIX", "0.039000", "2026-12-02T08:00:00.000Z"},
	}})

	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("EET", 2*3600))
	end := start.Add(72 * time.Hour)

	prices, err := repo.FetchSpotPriceHistory(SpotPriceQuery{}, start, end)
	require.NoError(t, err)

	assert.Equal(t, "2026-11-30T22:00:00Z", (*calls)[0].Get("StartTime"), "sent in UTC")
	assert.Empty(t, (*calls)[0].Get("AvailabilityZone"), "no zone filter unless asked")

	require.Len(t, prices, 3)
	assert.Equal(t, types.InstanceTypeC5Large, prices[0].InstanceType)
	assert.InDelta(t, 0.039, prices[1].PricePerHour, 1e-9, "same zone and type in time order")
	assert.InDelta(t, 0.0381, prices[2].PricePerHour, 1e-9)
}

func TestFetchSpotPriceHistoryRejectsInvertedWindow(t *testing.T) {
	repo, calls := newSpotStub(t, nil)

	now := time.Now()
	_, err := repo.FetchSpotPriceHistory(SpotPriceQuery{}, now, now.Add(-time.Hour))
	require.Error(t, err)
	assert.Empty(t, *calls, "rejected before any request")
}

func TestLatestSpotPricesSeparatesProductDescriptions(t *testing.T) {
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

	prices := LatestSpotPrices([]SpotPrice{
		{AvailabilityZone: "eu-west-1a", InstanceType: "m5.large", ProductDescription: "Windows", PricePerHour: 0.12, Timestamp: at},
		{AvailabilityZone: "eu-west-1a", InstanceType: "m5.large", ProductDescription: "Linux/UNIX", PricePerHour: 0.04, Timestamp: at},
	})

	require.Len(t, prices, 2, "a Windows price is not an older Linux price")
	assert.Equal(t, "Linux/UNIX", prices[0].ProductDescription)
}

func TestSpotPriceRoundTripsThroughGob(t *testing.T) {
	in := []SpotPrice{{
		AvailabilityZone:   "eu-west-1a",
		AvailabilityZoneId: "euw1-az1",
		InstanceType:       types.InstanceTypeM5Large,
		ProductDescription: "Linux/UNIX",
		PricePerHour:       0.0381,
		Timestamp:          time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC),
	}}

	var buf bytes.Buffer
	require.NoError(t, gob.NewEncoder(&buf).Encode(in))

	var out []SpotPrice
	require.NoError(t, gob.NewDecoder(&buf).Decode(&out))
	assert.Equal(t, in, out)
}
