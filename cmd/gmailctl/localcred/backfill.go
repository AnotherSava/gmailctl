package localcred

import (
	"context"
	"fmt"
	"os"
	"path"

	"google.golang.org/api/gmail/v1"

	"github.com/mbrt/gmailctl/cmd/gmailctl/cmd"
	"github.com/mbrt/gmailctl/internal/engine/api"
	"github.com/mbrt/gmailctl/internal/errors"
)

const backfillAuthMessage = `Backfill needs its own authorization with the gmail.modify scope,
which lets gmailctl read message labels and change them. Filter management
keeps using token.json with its narrower scopes.

`

// BackfillService returns a Gmail service authorized with gmail.modify,
// cached in its own token file so that plain apply never holds that scope.
// It checks the token with a request, so an expired or revoked one fails
// here, before apply changes anything, and the OAuth flow runs again.
func (Provider) BackfillService(ctx context.Context, cfgDir string) (*gmail.Service, error) {
	cpath := credentialsPath(cfgDir)
	tpath := backfillTokenPath(cfgDir)

	cred, err := os.Open(cpath)
	if err != nil {
		return nil, errors.WithDetails(fmt.Errorf("opening credentials: %w", err),
			"Run 'gmailctl init' first.")
	}
	defer cred.Close()
	auth, err := api.NewAuthenticatorWithScopes(cred, gmail.GmailModifyScope)
	if err != nil {
		return nil, err
	}

	if _, err := os.Stat(tpath); os.IsNotExist(err) {
		fmt.Print(backfillAuthMessage)
	}
	return openWorkingToken(ctx, auth, tpath, 0)
}

func backfillTokenPath(cfgDir string) string {
	return path.Join(cfgDir, "backfill-token.json")
}

// Verify that the interface is implemented.
var _ cmd.BackfillAPIProvider = Provider{}
