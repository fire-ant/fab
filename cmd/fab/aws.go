package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

var awsProfileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@+-]*$`)
var awsCredentialValue = regexp.MustCompile(`^[a-zA-Z0-9_+/=.~-]+$`)

func awsCredentialFile(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 || !awsProfileName.MatchString(args[0]) {
		return errors.New("usage: fab aws-credential-file PROFILE")
	}
	if file, ok := out.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return errors.New("pipe the credential file to a secret consumer")
		}
	}
	profile := args[0]
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(key, "AWS_") && key != "AWS_CONFIG_FILE"
	})
	env = append(env, "AWS_SHARED_CREDENTIALS_FILE="+os.DevNull, "AWS_EC2_METADATA_DISABLED=true", "AWS_CLI_AUTO_PROMPT=off")
	aws := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "aws", append(args, "--profile", profile, "--no-cli-pager")...)
		cmd.Env = env
		return cmd.Output()
	}
	session, err := aws("configure", "get", "sso_session")
	if err != nil || strings.TrimSpace(string(session)) == "" {
		return fmt.Errorf("AWS profile %s needs a configured sso_session", profile)
	}
	for _, field := range []string{"sso_account_id", "sso_role_name"} {
		value, err := aws("configure", "get", field)
		if err != nil || strings.TrimSpace(string(value)) == "" {
			return fmt.Errorf("AWS SSO profile %s needs %s", profile, field)
		}
	}
	raw, err := aws("configure", "export-credentials", "--format", "process")
	if err != nil {
		return fmt.Errorf("AWS SSO credentials unavailable for %s. Run aws sso login --profile %s and verify the role with aws sts get-caller-identity", profile, profile)
	}
	var credentials struct {
		Version                                    int
		AccessKeyID, SecretAccessKey, SessionToken string
		Expiration                                 time.Time
	}
	if err := json.Unmarshal(raw, &credentials); err != nil || credentials.Version != 1 ||
		!awsCredentialValue.MatchString(credentials.AccessKeyID) || !awsCredentialValue.MatchString(credentials.SecretAccessKey) ||
		!awsCredentialValue.MatchString(credentials.SessionToken) || !credentials.Expiration.After(time.Now().Add(time.Minute)) {
		return errors.New("AWS returned invalid or expiring temporary credentials")
	}
	_, err = fmt.Fprintf(out, "[default]\naws_access_key_id = %s\naws_secret_access_key = %s\naws_session_token = %s\n",
		credentials.AccessKeyID, credentials.SecretAccessKey, credentials.SessionToken)
	return err
}
