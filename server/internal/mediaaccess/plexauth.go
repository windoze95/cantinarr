package mediaaccess

import (
	"context"
	"errors"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/plex"
)

func (s *Service) SetPlexAuth(a *auth.Service) { s.plexAuth = a; a.SetPlexDirectory(s) }

// OnPlexClaim is the auth service's OIDC observer: the provider said which Plex
// account a user who just signed in has. Off the request, because plex.tv may
// be slow or down and a missing link must never hold up sign-in. Sign-ins that
// overlap share one pass.
func (h *Handler) OnPlexClaim(userID, plexAccountID int64) {
	claim := [2]int64{userID, plexAccountID}
	if _, running := h.svc.plexClaims.LoadOrStore(claim, true); running {
		return
	}
	h.svc.background(func() {
		defer h.svc.plexClaims.Delete(claim)
		ctx, cancel := context.WithTimeout(context.Background(), inviteBudget)
		defer cancel()
		linked, err := h.svc.linkClaimedPlex(ctx, userID, plexAccountID)
		if err != nil {
			h.svc.logger.Warn("mediaaccess: plex claim not linked", "err", err, "user_id", userID)
		}
		if linked > 0 {
			h.notifyConfigChanged()
		}
	})
}

// linkClaimedPlex links the user on every Plex server whose own list has an
// accepted share with (or ownership by) the claimed account ID. It only adds:
// an existing link, a link removed by hand, and an account that belongs to
// another user all stay as they are, and sharing in Plex is never changed.
func (s *Service) linkClaimedPlex(ctx context.Context, userID, plexAccountID int64) (int, error) {
	open, err := s.plexServersToLink(userID, plexAccountID)
	if err != nil || len(open) == 0 {
		return 0, err
	}
	servers, err := s.plexAccounts(ctx, open)
	if err != nil {
		return 0, err
	}
	linked := 0
	var failed error
	for _, server := range servers {
		if server.Error != "" {
			failed = auth.ErrPlexUnavailable
			continue
		}
		for _, p := range server.Accounts {
			if !p.Accepted || p.Account.ID != plexAccountID {
				continue
			}
			account, err := s.linkClaimedServer(ctx, userID, plexAccountID, server.InstanceID, p.Account.Email, open[server.InstanceID])
			if err != nil {
				failed = err
				break
			}
			if account == nil {
				break
			}
			linked++
			if account.PlexIdentityError != "" {
				failed = errors.New(account.PlexIdentityError)
			}
			break
		}
	}
	return linked, failed
}

// linkClaimedServer links one server unless that is no longer wanted: reading
// Plex takes time, and what an administrator decided meanwhile wins. It then
// returns no account. wasGranted is whether the user held the server's grant
// before Plex was read.
func (s *Service) linkClaimedServer(ctx context.Context, userID, plexAccountID int64, instanceID, email string, wasGranted bool) (*Account, error) {
	unlock := s.lock(userID, instanceID)
	defer unlock()
	open, err := s.plexServersToLink(userID, plexAccountID)
	if err != nil {
		return nil, err
	}
	granted, wanted := open[instanceID]
	if !wanted || (wasGranted && !granted) {
		return nil, nil
	}
	account, err := s.linkAccountLocked(ctx, userID, instanceID, email)
	if err != nil {
		return nil, err
	}
	return &account, nil
}

// plexServersToLink lists the Plex instances where the user has no account and
// nobody removed one by hand, each with whether the user holds its grant. A
// Plex account confirmed for someone else, or a user confirmed as another Plex
// account, is a conflict.
func (s *Service) plexServersToLink(userID, plexAccountID int64) (map[string]bool, error) {
	var conflict bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM plex_identities WHERE (user_id=? AND plex_account_id!=?) OR (plex_account_id=? AND user_id!=?))", userID, plexAccountID, plexAccountID, userID).Scan(&conflict); err != nil {
		return nil, err
	}
	if conflict {
		return nil, auth.ErrPlexConflict
	}
	rows, err := s.db.Query(`SELECT id, EXISTS(SELECT 1 FROM user_instance_grants WHERE user_id=? AND instance_id=id)
 FROM service_instances WHERE service_type='plex'
 AND id NOT IN (SELECT instance_id FROM user_media_server_accounts WHERE user_id=?)
 AND id NOT IN (SELECT instance_id FROM user_media_server_unlinks WHERE user_id=?)`, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		var granted bool
		if err := rows.Scan(&id, &granted); err != nil {
			return nil, err
		}
		out[id] = granted
	}
	return out, rows.Err()
}

// PlexAccounts is a fresh, read-only directory of configured servers. The
// owner's ID comes from user verification and ownership from resources; a
// cached owner email, pending invitation, or friendship proves no access.
func (s *Service) PlexAccounts(ctx context.Context) ([]auth.PlexServerAccounts, error) {
	return s.plexAccounts(ctx, nil)
}

// plexAccounts reads the servers named in only, or every server when it is nil.
func (s *Service) plexAccounts(ctx context.Context, only map[string]bool) ([]auth.PlexServerAccounts, error) {
	instances, err := s.store.ListAll()
	if err != nil {
		return nil, auth.ErrPlexUnavailable
	}
	out := []auth.PlexServerAccounts{}
	for _, listed := range instances {
		if _, asked := only[listed.ID]; listed.ServiceType != "plex" || (only != nil && !asked) {
			continue
		}
		server := auth.PlexServerAccounts{InstanceID: listed.ID, Name: listed.Name}
		read := func() error {
			revision, err := auth.PlexInstanceRevision(s.db, listed.ID)
			if err != nil {
				return err
			}
			inst, err := s.store.Get(listed.ID)
			if err != nil || inst == nil || inst.ServiceType != "plex" || inst.MediaServerConfigInvalid || inst.MediaServerConfig.MachineIdentifier == "" {
				return auth.ErrPlexUnavailable
			}
			check, err := auth.PlexInstanceRevision(s.db, listed.ID)
			if err != nil || check != revision {
				return auth.ErrPlexUnavailable
			}
			c := plex.NewClientAt(inst.URL)
			cfg := inst.MediaServerConfig
			owner, err := c.GetUser(ctx, cfg.ClientID, inst.APIKey)
			if err != nil || owner.ID <= 0 {
				return auth.ErrPlexUnavailable
			}
			owned, err := c.ListServers(ctx, cfg.ClientID, inst.APIKey)
			if err != nil {
				return auth.ErrPlexUnavailable
			}
			owns := false
			for _, r := range owned {
				if r.ClientIdentifier == cfg.MachineIdentifier {
					owns = true
					break
				}
			}
			if !owns {
				return auth.ErrPlexUnavailable
			}
			shares, err := c.ListShares(ctx, cfg.ClientID, inst.APIKey, cfg.MachineIdentifier)
			if err != nil {
				return auth.ErrPlexUnavailable
			}
			server.Revision = revision
			server.Accounts = append(server.Accounts, auth.PlexSharedAccount{Account: *owner, Accepted: true})
			for _, share := range shares {
				if share.UserID > 0 {
					server.Accounts = append(server.Accounts, auth.PlexSharedAccount{Account: plex.Account{ID: share.UserID, Email: share.Email, Username: share.Username}, Accepted: share.Accepted})
				}
			}
			return nil
		}
		if err := read(); err != nil {
			server.Error = "Plex account and share data could not be verified."
			server.Accounts = nil
		}
		out = append(out, server)
	}
	return out, nil
}
