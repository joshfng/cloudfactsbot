package main

import (
	"context"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// ssmSource reads every parameter under one path prefix. SecureString
// parameters are never decrypted: WithDecryption is false and they are
// returned as sensitive, so selectOutputs drops them by name.
type ssmSource struct {
	client *ssm.Client
	path   string
}

func newSSMSource(ctx context.Context, c *ssmConfig) (*ssmSource, error) {
	opts := []func(*awsconfig.LoadOptions) error{}
	if c.Region != "" {
		opts = append(opts, awsconfig.WithRegion(c.Region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &ssmSource{client: ssm.NewFromConfig(cfg), path: c.Path}, nil
}

func (s *ssmSource) observe(ctx context.Context) (map[string]Value, error) {
	out := map[string]Value{}
	p := ssm.NewGetParametersByPathPaginator(s.client, &ssm.GetParametersByPathInput{
		Path:           aws.String(s.path),
		Recursive:      aws.Bool(true),
		WithDecryption: aws.Bool(false),
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, prm := range page.Parameters {
			key := strings.TrimPrefix(aws.ToString(prm.Name), s.path)
			if prm.Type == types.ParameterTypeSecureString {
				out[key] = Value{Sensitive: true}
				continue
			}
			out[key] = Value{Data: aws.ToString(prm.Value)}
		}
	}
	return out, nil
}
