// Package aws deploys a site to an S3 bucket and invalidates the CloudFront
// distribution in front of it.
package aws

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/s3api"
	"github.com/garyburd/vaultsite/site"
)

// defaultRegion is the endpoint region for bucket-location and CloudFront
// queries, and the region of buckets without a location constraint.
const defaultRegion = "us-east-1"

// Tests replace connect.
var connect = connectAWS

// connectAWS returns the site's bucket and CDN using the standard credential
// chain. It discovers an unspecified bucket region or distribution
// from cfg. The CDN is nil if withCDN is false or no distribution matches.
// It sets no ACLs or policies.
func connectAWS(ctx context.Context, cfg *site.Config, withCDN bool) (deploy.Bucket, invalidator, error) {
	awscfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("loading AWS configuration: %w", err)
	}

	region := cfg.S3.Region
	if region == "" {
		c := s3.NewFromConfig(awscfg, func(o *s3.Options) { o.Region = defaultRegion })
		out, err := c.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String(cfg.S3.Bucket)})
		if err != nil {
			return nil, nil, fmt.Errorf("finding the region of bucket %s: %w", cfg.S3.Bucket, err)
		}
		// Normalize legacy region names.
		switch region = string(out.LocationConstraint); region {
		case "":
			region = defaultRegion
		case "EU":
			region = "eu-west-1"
		}
	}
	bucket := s3api.New(s3.NewFromConfig(awscfg, func(o *s3.Options) { o.Region = region }), cfg.S3.Bucket)
	if !withCDN {
		return bucket, nil, nil
	}

	cf := cloudfront.NewFromConfig(awscfg, func(o *cloudfront.Options) { o.Region = defaultRegion })
	id := cfg.S3.DistributionID
	if id == "" {
		if id, err = findDistribution(ctx, cf, cfg.Host()); err != nil {
			return nil, nil, fmt.Errorf("finding the CloudFront distribution for %s: %w", cfg.Host(), err)
		}
	}
	if id == "" {
		// Return a nil interface, not a typed nil.
		return bucket, nil, nil
	}
	return bucket, &cloudFront{client: cf, id: id}, nil
}

// findDistribution returns the ID of the distribution that has host among
// its aliases, or "".
func findDistribution(ctx context.Context, cf *cloudfront.Client, host string) (string, error) {
	p := cloudfront.NewListDistributionsPaginator(cf, &cloudfront.ListDistributionsInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return "", err
		}
		if page.DistributionList == nil {
			continue
		}
		for _, d := range page.DistributionList.Items {
			if d.Aliases == nil {
				continue
			}
			for _, a := range d.Aliases.Items {
				if strings.EqualFold(a, host) {
					return aws.ToString(d.Id), nil
				}
			}
		}
	}
	return "", nil
}

type cloudFront struct {
	client *cloudfront.Client
	id     string
}

func (c *cloudFront) InvalidateAll(ctx context.Context) (string, error) {
	out, err := c.client.CreateInvalidation(ctx, &cloudfront.CreateInvalidationInput{
		DistributionId: aws.String(c.id),
		InvalidationBatch: &cftypes.InvalidationBatch{
			// Reuse the reference on retries; each deployment gets a new one.
			CallerReference: aws.String("vaultsite-" + strconv.FormatInt(time.Now().UnixNano(), 10)),
			Paths:           &cftypes.Paths{Quantity: aws.Int32(1), Items: []string{"/*"}},
		},
	})
	if err != nil {
		return "", err
	}
	if out.Invalidation == nil {
		return "", nil
	}
	return aws.ToString(out.Invalidation.Id), nil
}
