package mailer

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sesv2types "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

// SES is the one SES v2 call the mailer makes (design §5, The send; §9.0:
// its IAM action is ses:SendRawEmail).
type SES interface {
	SendEmail(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// sesSendFunc is SES as a method value. The production client is stored
// as its bound SendEmail, never as *sesv2.Client in the SES interface:
// html/template's method retention would keep every exported method of a
// client stored in an interface, about 3 MB of sesv2 in the platform
// binary (.amadan/ci.d/20-cross@5, discussion #275).
type sesSendFunc func(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)

func (f sesSendFunc) SendEmail(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	return f(ctx, in, opts...)
}

// awsConfigs builds the mailer's two AWS configs from one key: SES in the
// mail region, S3 in the deployment bucket's region. Both come from
// rootaws.LoadStaticConfig, which refuses AWS_PROFILE, empties the shared
// config files and disables IMDS; the mailer never uses the default chain.
func awsConfigs(ctx context.Context, k Key, mailRegion, deployRegion string) (sesCfg, s3Cfg aws.Config, err error) {
	sesCfg, err = rootaws.LoadStaticConfig(ctx, k.ID, k.Secret, awsconfig.WithRegion(mailRegion))
	if err != nil {
		return aws.Config{}, aws.Config{}, err
	}
	s3Cfg, err = rootaws.LoadStaticConfig(ctx, k.ID, k.Secret, awsconfig.WithRegion(deployRegion))
	if err != nil {
		return aws.Config{}, aws.Config{}, err
	}
	return sesCfg, s3Cfg, nil
}

// AWSClients is the production client builder: an SES v2 client in the
// mail region and the deployment bucket's store in its region, both over
// the key it is given.
func AWSClients(mailRegion, deployRegion, bucket string) func(context.Context, Key) (SES, release.Store, error) {
	return func(ctx context.Context, k Key) (SES, release.Store, error) {
		sesCfg, s3Cfg, err := awsConfigs(ctx, k, mailRegion, deployRegion)
		if err != nil {
			return nil, nil, err
		}
		return sesSendFunc(sesv2.NewFromConfig(sesCfg).SendEmail), release.NewS3StoreFromConfig(s3Cfg, bucket), nil
	}
}

// sendInput is the SendEmail call for an admitted, stripped message: the
// raw content, the envelope as an explicit Destination (never the
// headers), the domain's configuration set (always: admit refuses a domain
// with none), the account's
// tenant only when the sender has one, and the three attribution tags the
// console believes from the mailer alone (decision 6).
func sendInput(req mailsubmit.SendRequest, d decision, stripped []byte) *sesv2.SendEmailInput {
	in := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(d.from),
		Destination:      &sesv2types.Destination{ToAddresses: append([]string(nil), d.to...)},
		Content:          &sesv2types.EmailContent{Raw: &sesv2types.RawMessage{Data: stripped}},
		// Always set: admit refuses a domain with no set (§9.0).
		ConfigurationSetName: aws.String(d.configSet),
		EmailTags: []sesv2types.MessageTag{
			{Name: aws.String(mailwire.TagAccount), Value: aws.String(req.Account)},
			{Name: aws.String(mailwire.TagApp), Value: aws.String(req.App)},
			{Name: aws.String(mailwire.TagSender), Value: aws.String(mailwire.SenderTag(senderIDOf(d)))},
		},
	}
	// The tenant comes from the APP sender (instance senders decision 9): an
	// instance sender has no TenantARN of its own and sends with its app's.
	if d.tenant != "" {
		in.TenantName = aws.String(d.tenant)
	}
	return in
}

// sesRefusal maps an SES error to the verb's answer: a rejected message is
// 400 REJECTED; throttling is 429 RATE, Retry-After 1; everything else,
// sending paused and a suspended account among them, is 503
// MAILER_UNAVAILABLE.
func sesRefusal(err error) (status int, code, retryAfter string) {
	var rejected *sesv2types.MessageRejected
	if errors.As(err, &rejected) {
		return http.StatusBadRequest, mailsubmit.CodeRejected, ""
	}
	var tooMany *sesv2types.TooManyRequestsException
	if errors.As(err, &tooMany) {
		return http.StatusTooManyRequests, mailsubmit.CodeRate, "1"
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch c := apiErr.ErrorCode(); {
		case c == "MessageRejected":
			return http.StatusBadRequest, mailsubmit.CodeRejected, ""
		case strings.Contains(c, "TooManyRequests"), strings.Contains(c, "Throttl"):
			return http.StatusTooManyRequests, mailsubmit.CodeRate, "1"
		}
	}
	return http.StatusServiceUnavailable, mailsubmit.CodeMailerUnavailable, ""
}

// definiteRefusal reports whether SES answered the call with an error, so
// the message was certainly not accepted and its cap slot can be given
// back. A cancelled or timed-out call, or a transport failure, may have
// been accepted before the answer was lost: its slot is kept (review round
// 1, Task 5 P2-1), so an unknown send counts against the cap.
func definiteRefusal(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr)
}

// credentialCodes are the AWS answers that mean the mailer's key itself is
// not working: no retry fixes them, and the box must say so (review round
// 1, Task 5 P2-2).
var credentialCodes = map[string]bool{
	"InvalidAccessKeyId": true, "SignatureDoesNotMatch": true, "RequestTimeTooSkewed": true,
	"ExpiredToken": true, "ExpiredTokenException": true, "InvalidClientTokenId": true,
	"UnrecognizedClientException": true, "IncompleteSignature": true, "MissingAuthenticationToken": true,
}

// credentialError reports whether err is one of credentialCodes.
func credentialError(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && credentialCodes[apiErr.ErrorCode()]
}

// senderIDOf is the decision's sender id, "app" for a decision built before
// the id was carried.
func senderIDOf(d decision) string {
	if d.senderID == "" {
		return mailwire.SenderAppID
	}
	return d.senderID
}
