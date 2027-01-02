package netcred

import (
	"fmt"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The placeholders of the AWS key pair that the proxy signs with. An AWS SDK signs with
// them, and iron-proxy's aws_auth transform replaces the signature, so the SDK has to accept
// them: a key ID is 20 characters, the four letters "AKIA" of a long term key and then upper
// case letters and digits, and a secret access key is 40 characters of the base64 alphabet.
// That is the shape that AWS keys have. It was not checked against every SDK: a person's
// check with a real SDK is in docs/development/testing.md.
const (
	awsKeyIDPrefix   = "AKIA"
	awsKeyIDAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	awsKeyIDLen      = 20
	awsSecretAlpha   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	awsSecretLen     = 40
)

// NewAWSKeyID returns a placeholder for AWS_ACCESS_KEY_ID: "AKIA" and 16 random upper
// case letters and digits.
func NewAWSKeyID(src Source) ([]byte, error) {
	r, err := randomString(awsKeyIDLen-len(awsKeyIDPrefix), awsKeyIDAlphabet, src)
	if err != nil {
		return nil, err
	}
	return append([]byte(awsKeyIDPrefix), r...), nil
}

// NewAWSSecretKey returns a placeholder for AWS_SECRET_ACCESS_KEY: 40 random characters of
// the base64 alphabet.
func NewAWSSecretKey(src Source) ([]byte, error) {
	return randomString(awsSecretLen, awsSecretAlpha, src)
}

// newFor makes the placeholder for the variable called name, which has value.
func newFor(name string, value []byte, src Source) ([]byte, error) {
	switch name {
	case netpolicy.AWSAccessKeyIDName:
		return NewAWSKeyID(src)
	case netpolicy.AWSSecretAccessKeyName:
		return NewAWSSecretKey(src)
	}
	return New(value, src)
}

// awsPairError names the one of the pair that is missing, never a value.
func awsPairError(have string) error {
	missing := netpolicy.AWSSecretAccessKeyName
	if have == netpolicy.AWSSecretAccessKeyName {
		missing = netpolicy.AWSAccessKeyIDName
	}
	return fmt.Errorf("[secrets] has %s and no %s. The proxy signs AWS requests with the two together, so it needs both. Add %s to the secrets source, or take %s out of it and put %s in passthrough_vars instead, where the container holds the real value and the proxy gives it no protection",
		have, missing, missing, have, have)
}
