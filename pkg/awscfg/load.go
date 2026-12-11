package awscfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	sdkconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"golang.org/x/net/http/httpproxy"

	"github.com/cloudboss/unobin/pkg/ptr"
)

// Load builds an aws.Config from c through the SDK's default
// credential chain. A nil c uses the chain with no overrides. When an
// object-store endpoint override is set, request and response
// checksums relax to when-required, since stores outside AWS commonly
// reject the data-integrity headers.
func (c *Configuration) Validate() error {
	if c == nil {
		return nil
	}
	if c.AssumeRole != nil && c.AssumeRoleWithWebIdentity != nil {
		return errors.New(
			"aws: assume-role and assume-role-with-web-identity are mutually exclusive")
	}
	if c.MaxAttempts != nil && *c.MaxAttempts <= 0 {
		return fmt.Errorf("aws: max-attempts must be positive, got %d", *c.MaxAttempts)
	}
	if c.AssumeRole != nil {
		if c.AssumeRole.RoleArn == "" {
			return errors.New("aws: assume-role: role-arn is required")
		}
		if c.AssumeRole.DurationSeconds != nil && *c.AssumeRole.DurationSeconds <= 0 {
			return fmt.Errorf(
				"aws: assume-role: duration-seconds must be positive, got %d",
				*c.AssumeRole.DurationSeconds,
			)
		}
	}
	if c.AssumeRoleWithWebIdentity != nil {
		if c.AssumeRoleWithWebIdentity.RoleArn == "" {
			return errors.New("aws: assume-role-with-web-identity: role-arn is required")
		}
		if c.AssumeRoleWithWebIdentity.WebIdentityTokenFile == "" {
			return errors.New(
				"aws: assume-role-with-web-identity: web-identity-token-file is required")
		}
		if c.AssumeRoleWithWebIdentity.DurationSeconds != nil &&
			*c.AssumeRoleWithWebIdentity.DurationSeconds <= 0 {
			return fmt.Errorf(
				"aws: assume-role-with-web-identity: duration-seconds must be positive, got %d",
				*c.AssumeRoleWithWebIdentity.DurationSeconds,
			)
		}
	}
	return nil
}

func Load(ctx context.Context, c *Configuration) (aws.Config, error) {
	if c == nil {
		return sdkconfig.LoadDefaultConfig(ctx)
	}
	if err := c.Validate(); err != nil {
		return aws.Config{}, err
	}
	opts, err := loadOptions(c)
	if err != nil {
		return aws.Config{}, err
	}
	awsCfg, err := sdkconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, err
	}
	if c.AssumeRole != nil {
		if err := applyAssumeRole(&awsCfg, c); err != nil {
			return aws.Config{}, err
		}
	}
	if c.AssumeRoleWithWebIdentity != nil {
		if err := applyWebIdentity(&awsCfg, c); err != nil {
			return aws.Config{}, err
		}
	}
	return awsCfg, nil
}

func loadOptions(c *Configuration) ([]func(*sdkconfig.LoadOptions) error, error) {
	var opts []func(*sdkconfig.LoadOptions) error
	if v := ptr.Value(c.Region); v != "" {
		opts = append(opts, sdkconfig.WithRegion(v))
	}
	if v := ptr.Value(c.Profile); v != "" {
		opts = append(opts, sdkconfig.WithSharedConfigProfile(v))
	}
	if vs := listValues(c.SharedConfigFiles); len(vs) > 0 {
		opts = append(opts, sdkconfig.WithSharedConfigFiles(vs))
	}
	if vs := listValues(c.SharedCredentialsFiles); len(vs) > 0 {
		opts = append(opts, sdkconfig.WithSharedCredentialsFiles(vs))
	}
	if c.MaxAttempts != nil {
		if *c.MaxAttempts <= 0 {
			return nil, fmt.Errorf("aws: max-attempts must be positive, got %d", *c.MaxAttempts)
		}
		opts = append(opts, sdkconfig.WithRetryMaxAttempts(int(*c.MaxAttempts)))
	}
	if v := ptr.Value(c.RetryMode); v != "" {
		mode, err := retryMode(v)
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdkconfig.WithRetryMode(mode))
	}
	if v := ptr.Value(c.EndpointURL); v != "" {
		opts = append(opts, sdkconfig.WithBaseEndpoint(v))
	}
	if v := ptr.Value(c.CustomCABundle); v != "" {
		pemBytes, err := os.ReadFile(v)
		if err != nil {
			return nil, fmt.Errorf("aws: custom-ca-bundle: %w", err)
		}
		opts = append(opts, sdkconfig.WithCustomCABundle(bytes.NewReader(pemBytes)))
	}
	if ptr.Value(c.HTTPProxy) != "" || ptr.Value(c.HTTPSProxy) != "" ||
		ptr.Value(c.NoProxy) != "" {
		opts = append(opts, sdkconfig.WithHTTPClient(proxyHTTPClient(c)))
	}
	if c.S3Endpoint() != "" {
		opts = append(opts,
			sdkconfig.WithRequestChecksumCalculation(aws.RequestChecksumCalculationWhenRequired),
			sdkconfig.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired))
	}
	return opts, nil
}

func retryMode(v string) (aws.RetryMode, error) {
	switch v {
	case "standard":
		return aws.RetryModeStandard, nil
	case "adaptive":
		return aws.RetryModeAdaptive, nil
	}
	return "", fmt.Errorf("aws: retry-mode must be standard or adaptive, got '%s'", v)
}

// proxyConfig starts from the proxy env vars and overrides whichever
// of http-proxy, https-proxy, and no-proxy are set, so a partial
// override keeps the env behavior for the rest.
func proxyConfig(c *Configuration) *httpproxy.Config {
	pc := httpproxy.FromEnvironment()
	if v := ptr.Value(c.HTTPProxy); v != "" {
		pc.HTTPProxy = v
	}
	if v := ptr.Value(c.HTTPSProxy); v != "" {
		pc.HTTPSProxy = v
	}
	if v := ptr.Value(c.NoProxy); v != "" {
		pc.NoProxy = v
	}
	return pc
}

func proxyHTTPClient(c *Configuration) *awshttp.BuildableClient {
	pf := proxyConfig(c).ProxyFunc()
	return awshttp.NewBuildableClient().WithTransportOptions(func(tr *http.Transport) {
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			return pf(req.URL)
		}
	})
}

func applyAssumeRole(awsCfg *aws.Config, c *Configuration) error {
	ar := c.AssumeRole
	if ar.RoleArn == "" {
		return errors.New("aws: assume-role: role-arn is required")
	}
	provider := stscreds.NewAssumeRoleProvider(stsClient(*awsCfg, c), ar.RoleArn,
		func(o *stscreds.AssumeRoleOptions) {
			if v := ptr.Value(ar.RoleSessionName); v != "" {
				o.RoleSessionName = v
			}
			if v := ptr.Value(ar.ExternalId); v != "" {
				o.ExternalID = aws.String(v)
			}
			if ar.DurationSeconds != nil && *ar.DurationSeconds > 0 {
				o.Duration = time.Duration(*ar.DurationSeconds) * time.Second
			}
			if v := ptr.Value(ar.Policy); v != "" {
				o.Policy = aws.String(v)
			}
			for _, arn := range listValues(ar.PolicyArns) {
				o.PolicyARNs = append(o.PolicyARNs,
					ststypes.PolicyDescriptorType{Arn: aws.String(arn)})
			}
			if v := ptr.Value(ar.SourceIdentity); v != "" {
				o.SourceIdentity = aws.String(v)
			}
			tags := mapValues(ar.Tags)
			for _, k := range slices.Sorted(maps.Keys(tags)) {
				o.Tags = append(o.Tags,
					ststypes.Tag{Key: aws.String(k), Value: aws.String(tags[k])})
			}
			o.TransitiveTagKeys = append(
				o.TransitiveTagKeys, listValues(ar.TransitiveTagKeys)...)
		})
	awsCfg.Credentials = aws.NewCredentialsCache(provider)
	return nil
}

func applyWebIdentity(awsCfg *aws.Config, c *Configuration) error {
	wi := c.AssumeRoleWithWebIdentity
	if wi.RoleArn == "" {
		return errors.New("aws: assume-role-with-web-identity: role-arn is required")
	}
	if wi.WebIdentityTokenFile == "" {
		return errors.New(
			"aws: assume-role-with-web-identity: web-identity-token-file is required")
	}
	provider := stscreds.NewWebIdentityRoleProvider(stsClient(*awsCfg, c),
		wi.RoleArn, stscreds.IdentityTokenFile(wi.WebIdentityTokenFile),
		func(o *stscreds.WebIdentityRoleOptions) {
			if v := ptr.Value(wi.RoleSessionName); v != "" {
				o.RoleSessionName = v
			}
			if wi.DurationSeconds != nil && *wi.DurationSeconds > 0 {
				o.Duration = time.Duration(*wi.DurationSeconds) * time.Second
			}
			if v := ptr.Value(wi.Policy); v != "" {
				o.Policy = aws.String(v)
			}
			for _, arn := range listValues(wi.PolicyArns) {
				o.PolicyARNs = append(o.PolicyARNs,
					ststypes.PolicyDescriptorType{Arn: aws.String(arn)})
			}
		})
	awsCfg.Credentials = aws.NewCredentialsCache(provider)
	return nil
}

// stsClient builds the STS client role assumption goes through,
// honoring a per-service or global endpoint override.
func stsClient(awsCfg aws.Config, c *Configuration) *sts.Client {
	return sts.NewFromConfig(awsCfg, func(o *sts.Options) {
		if ep := c.STSEndpoint(); ep != "" {
			o.BaseEndpoint = aws.String(ep)
		}
	})
}
