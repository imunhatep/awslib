package pricing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	ptypes "github.com/imunhatep/awslib/provider/types"
	v3 "github.com/imunhatep/awslib/provider/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpointRegion(t *testing.T) {
	cases := map[ptypes.AwsRegion]ptypes.AwsRegion{
		"us-east-1":      "us-east-1",
		"us-west-2":      "us-east-1",
		"sa-east-1":      "us-east-1",
		"eu-west-1":      "eu-central-1",
		"eu-central-1":   "eu-central-1",
		"ap-southeast-1": "ap-south-1",
		"ap-south-1":     "ap-south-1",
		"cn-north-1":     "cn-northwest-1",
		"us-gov-west-1":  "us-gov-west-1",
	}

	for region, want := range cases {
		assert.Equal(t, want, EndpointRegion(region), region)
	}
}

var signingRegion = regexp.MustCompile(`Credential=[^/]+/[0-9]+/([^/]+)/pricing/`)

// newPricingStub answers GetProducts with one m5.large product and reports the
// region each request was signed for, which is the endpoint region the SDK chose.
func newPricingStub(t *testing.T, region string) (*PricingRepository, *[]string) {
	t.Helper()

	var signed []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := signingRegion.FindStringSubmatch(r.Header.Get("Authorization"))
		require.Len(t, m, 2, "request is SigV4-signed for the pricing service")
		signed = append(signed, m[1])

		product := `{"product":{"productFamily":"Compute Instance","sku":"SKU1","attributes":{"instanceType":"m5.large"}},` +
			`"terms":{"OnDemand":{"t":{"priceDimensions":{"d":{"pricePerUnit":{"USD":"0.1070000000"}}}}}}}`

		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"FormatVersion": "aws_v1",
			"PriceList":     []string{product},
		}))
	}))
	t.Cleanup(srv.Close)

	client, err := v3.NewClientForAccount(context.Background(), "123456789012",
		config.WithRegion(region),
		config.WithBaseEndpoint(srv.URL),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("AKIATEST", "secret", "")),
		config.WithRetryMaxAttempts(1),
	)
	require.NoError(t, err)

	return NewPricingRepository(context.Background(), client), &signed
}

// A client in a region without a Pricing endpoint calls the nearest one instead of
// resolving a host that does not exist; the region priced is still the one asked.
func TestPricingCallsArePinnedToAnEndpointRegion(t *testing.T) {
	repo, signed := newPricingStub(t, "eu-west-1")

	product, err := repo.GetInstancePricing("eu-west-1", "m5.large")
	require.NoError(t, err)
	require.NotNil(t, product)

	assert.Equal(t, []string{"eu-central-1"}, *signed)

	price, ok := product.GetOnDemandPricePerHour()
	assert.True(t, ok)
	assert.InDelta(t, 0.107, price, 1e-9)
}

func TestPricingCallsStayInAnEndpointRegion(t *testing.T) {
	repo, signed := newPricingStub(t, "us-east-1")

	_, err := repo.GetInstancePricingByRegion("ap-southeast-1")
	require.NoError(t, err)

	assert.Equal(t, []string{"us-east-1"}, *signed)
}

func TestGetOnDemandPricePerHourWithoutATerm(t *testing.T) {
	_, ok := Ec2Product{}.GetOnDemandPricePerHour()
	assert.False(t, ok, "N/A is not a price of zero")
}
