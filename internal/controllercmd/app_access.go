package controllercmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"hostlier/internal/appaccess"
	"hostlier/internal/emailauth"
)

// runAppAccess implements `hostlier-controller app-access test-email --to ADDRESS [--config PATH]`,
// which sends one sample sign-in code through the app access sender without touching controller state.
func runAppAccess(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] != "test-email" {
		return errors.New("usage: hostlier-controller app-access test-email --to ADDRESS [--config PATH]")
	}
	flags := flag.NewFlagSet("app-access test-email", flag.ContinueOnError)
	flags.SetOutput(errOut)
	path := flags.String("config", appaccess.DefaultConfigPath, "app access configuration file")
	to := flags.String("to", "", "address that receives the test code")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	address, err := emailauth.Address(*to)
	if err != nil {
		return fmt.Errorf("--to: %w", err)
	}
	settings, err := appaccess.LoadSettings(*path)
	if err != nil {
		return err
	}
	if settings == nil {
		return fmt.Errorf("%s does not exist; create it before testing app access email", *path)
	}
	message := emailauth.Message{Email: address, Code: "000000", ExpiresInSeconds: int(settings.CodeTTL.Seconds()), Controller: "test", DeviceName: "Hostlier app access test", Purpose: emailauth.PurposeAppAccess, App: "test"}
	if err := settings.Sender.Send(ctx, message); err != nil {
		return fmt.Errorf("test email was not sent: %w", err)
	}
	fmt.Fprintf(out, "Sent a test app access email to %s using %s.\n", address, *path)
	return nil
}
