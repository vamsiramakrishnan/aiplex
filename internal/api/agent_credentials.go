package api

import (
	"context"
	"fmt"
	"net/http"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
)

// Acquire native SDK credentials only after managed admission. Connection
// validation stays pure; signing-account attestation precedes dispatch claim.
type lazyAWSAgentCredentials struct {
	handler      *ConnectedHandler
	request      *http.Request
	tenant       string
	connection   cloudagents.Connection
	identityType string
	service      string
}

func (l lazyAWSAgentCredentials) ValidateConnection(c cloudagents.Connection) error {
	if c != l.connection {
		return fmt.Errorf("AWS connection identity changed")
	}
	return (cloudagents.SigV4Credentials{Region: c.Region, Service: l.service}).ValidateConnection(c)
}
func (l lazyAWSAgentCredentials) Authenticate(ctx context.Context, r *http.Request) error {
	var source aws.CredentialsProvider
	if l.identityType == "aws-sts-web-identity" {
		creds, _, err := l.handler.Runtime.AWSCredentials(outboundTokenContext(ctx, l.request), l.tenant, l.connection.IdentityRef)
		if err != nil {
			return err
		}
		source = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return creds, nil
		})
	} else {
		cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(l.connection.Region))
		if err != nil {
			return err
		}
		source = cfg.Credentials
	}
	if err := l.handler.verifyLinkedBedrockAccount(ctx, l.tenant, l.connection, source); err != nil {
		return fmt.Errorf("native signing account could not be attested")
	}
	return (cloudagents.SigV4Credentials{Source: source, Region: l.connection.Region, Service: l.service}).Authenticate(ctx, r)
}
