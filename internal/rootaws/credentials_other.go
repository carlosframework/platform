//go:build !linux && !darwin

package rootaws

import (
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func readStaticCredentials(string) (aws.Credentials, error) {
	return aws.Credentials{}, fmt.Errorf("root static credentials require Linux or Darwin")
}
