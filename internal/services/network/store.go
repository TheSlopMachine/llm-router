package network

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// store owns the network rows of both database files.
type store struct {
	database *db.Database
}

func (s store) networks(ctx context.Context) ([]record.Network, error) {
	rows, err := query.Find[record.Network](ctx, s.database.Handle)
	if err != nil {
		return nil, db.Translate(err)
	}
	return rows, nil
}

func (s store) network(ctx context.Context, networkID string) (record.Network, error) {
	row, err := query.First[record.Network](ctx, s.database.Handle, clause.Eq{Column: "id", Value: networkID})
	if err != nil {
		return record.Network{}, db.Translate(err)
	}
	return row, nil
}

func (s store) networkBySlug(ctx context.Context, slug string) (record.Network, error) {
	row, err := query.First[record.Network](ctx, s.database.Handle, clause.Eq{Column: "slug", Value: slug})
	if err != nil {
		return record.Network{}, db.Translate(err)
	}
	return row, nil
}

// createNetwork stores a new membership with its first roster records in
// one transaction.
func (s store) createNetwork(ctx context.Context, row record.Network, records []SignedRecord) error {
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if err := query.Create(ctx, transaction, &row); err != nil {
			return db.Translate(err)
		}
		return insertRecords(ctx, transaction, row.ID, records)
	})
}

func (s store) updateNetworkFields(ctx context.Context, networkID string, fields map[string]any) error {
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		for column, value := range fields {
			if _, err := query.Update[record.Network](ctx, transaction, column, value, clause.Eq{Column: "id", Value: networkID}); err != nil {
				return db.Translate(err)
			}
		}
		return nil
	})
}

// deleteNetwork removes a membership. Foreign keys cascade its roster,
// invites and shares; cache rows clear explicitly afterwards.
func (s store) deleteNetwork(ctx context.Context, networkID string) error {
	if _, err := query.Delete[record.Network](ctx, s.database.Handle, clause.Eq{Column: "id", Value: networkID}); err != nil {
		return db.Translate(err)
	}
	if _, err := query.Delete[record.NetworkNodeState](ctx, s.database.Cache, clause.Eq{Column: "network_id", Value: networkID}); err != nil {
		return db.Translate(err)
	}
	if _, err := query.Delete[record.NetworkPeerTraffic](ctx, s.database.Cache, clause.Eq{Column: "network_id", Value: networkID}); err != nil {
		return db.Translate(err)
	}
	return nil
}

func (s store) records(ctx context.Context, networkID string) ([]SignedRecord, error) {
	rows, err := query.Find[record.NetworkRosterRecord](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID})
	if err != nil {
		return nil, db.Translate(err)
	}
	output := make([]SignedRecord, 0, len(rows))
	for _, row := range rows {
		output = append(output, SignedRecord{Body: row.Body, Signature: row.Signature})
	}
	return output, nil
}

// putRecords stores roster records, replacing a stored record with the same
// signer and sequence (the roster already chose which one wins).
func (s store) putRecords(ctx context.Context, networkID string, records []SignedRecord) error {
	if len(records) == 0 {
		return nil
	}
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return insertRecords(ctx, transaction, networkID, records)
	})
}

// putOwnRecord stores a record this node signed together with its new
// sequence, so a restart never reuses a sequence.
func (s store) putOwnRecord(ctx context.Context, networkID string, signed SignedRecord, sequence int64) error {
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if err := insertRecords(ctx, transaction, networkID, []SignedRecord{signed}); err != nil {
			return err
		}
		if _, err := query.Update[record.Network](ctx, transaction, "sequence", sequence, clause.Eq{Column: "id", Value: networkID}); err != nil {
			return db.Translate(err)
		}
		return nil
	})
}

func insertRecords(ctx context.Context, transaction *gorm.DB, networkID string, records []SignedRecord) error {
	for _, signed := range records {
		decoded, err := signed.decode()
		if err != nil {
			return err
		}
		row := record.NetworkRosterRecord{
			NetworkID:      networkID,
			SignerNodeID:   decoded.SignerNodeID,
			SignerSequence: decoded.SignerSequence,
			Body:           signed.Body,
			Signature:      signed.Signature,
		}
		conflict := clause.OnConflict{
			Columns:   []clause.Column{{Name: "network_id"}, {Name: "signer_node_id"}, {Name: "signer_sequence"}},
			DoUpdates: clause.AssignmentColumns([]string{"body", "signature"}),
		}
		if err := query.Create(ctx, transaction, &row, conflict); err != nil {
			return db.Translate(err)
		}
	}
	return nil
}

func (s store) invites(ctx context.Context, networkID string) ([]record.NetworkInvite, error) {
	rows, err := query.Find[record.NetworkInvite](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID})
	if err != nil {
		return nil, db.Translate(err)
	}
	return rows, nil
}

func (s store) createInvite(ctx context.Context, row record.NetworkInvite) error {
	if err := query.Create(ctx, s.database.Handle, &row); err != nil {
		return db.Translate(err)
	}
	return nil
}

func (s store) deleteInvite(ctx context.Context, networkID, inviteID string) error {
	affected, err := query.Delete[record.NetworkInvite](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID}, clause.Eq{Column: "id", Value: inviteID})
	if err != nil {
		return db.Translate(err)
	}
	if affected == 0 {
		return apierrors.NewNotFoundError("invite", inviteID)
	}
	return nil
}

// consumeInvite takes one use of an invite. It fails with the expired or
// used sentinel; a single-use invite disappears with its use.
func (s store) consumeInvite(ctx context.Context, networkID, inviteID string, now time.Time) (record.NetworkInvite, error) {
	var invite record.NetworkInvite
	err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.NetworkInvite](ctx, transaction, clause.Eq{Column: "network_id", Value: networkID}, clause.Eq{Column: "id", Value: inviteID})
		if err != nil {
			if errors.Is(db.Translate(err), apierrors.ErrNotFound) {
				return apierrors.ErrInviteExpired
			}
			return db.Translate(err)
		}
		if !now.Before(row.ExpiresAt) {
			return apierrors.ErrInviteExpired
		}
		if row.UsesLeft < 1 {
			return apierrors.ErrInviteUsed
		}
		invite = row
		if row.UsesLeft == 1 {
			_, err = query.Delete[record.NetworkInvite](ctx, transaction, clause.Eq{Column: "id", Value: row.ID})
		} else {
			_, err = query.Update[record.NetworkInvite](ctx, transaction, "uses_left", row.UsesLeft-1, clause.Eq{Column: "id", Value: row.ID})
		}
		if err != nil {
			return db.Translate(err)
		}
		return nil
	})
	return invite, err
}

func (s store) states(ctx context.Context, networkID string) ([]SignedState, error) {
	rows, err := query.Find[record.NetworkNodeState](ctx, s.database.Cache, clause.Eq{Column: "network_id", Value: networkID})
	if err != nil {
		return nil, db.Translate(err)
	}
	output := make([]SignedState, 0, len(rows))
	for _, row := range rows {
		output = append(output, SignedState{Body: row.Body, Signature: row.Signature})
	}
	return output, nil
}

func (s store) putState(ctx context.Context, networkID, nodeID string, signed SignedState) error {
	row := record.NetworkNodeState{NetworkID: networkID, NodeID: nodeID, Body: signed.Body, Signature: signed.Signature}
	conflict := clause.OnConflict{
		Columns:   []clause.Column{{Name: "network_id"}, {Name: "node_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"body", "signature"}),
	}
	if err := query.Create(ctx, s.database.Cache, &row, conflict); err != nil {
		return db.Translate(err)
	}
	return nil
}

func (s store) deleteState(ctx context.Context, networkID, nodeID string) error {
	if _, err := query.Delete[record.NetworkNodeState](ctx, s.database.Cache, clause.Eq{Column: "network_id", Value: networkID}, clause.Eq{Column: "node_id", Value: nodeID}); err != nil {
		return db.Translate(err)
	}
	return nil
}

// addTraffic adds request counts to the hour bucket of one peer.
func (s store) addTraffic(ctx context.Context, row record.NetworkPeerTraffic) error {
	return s.database.Cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		stored, err := query.First[record.NetworkPeerTraffic](ctx, transaction,
			clause.Eq{Column: "network_id", Value: row.NetworkID},
			clause.Eq{Column: "node_id", Value: row.NodeID},
			clause.Eq{Column: "hour", Value: row.Hour})
		switch {
		case err == nil:
			row.Served += stored.Served
			row.Sent += stored.Sent
			row.Failed += stored.Failed
		case !errors.Is(db.Translate(err), apierrors.ErrNotFound):
			return db.Translate(err)
		}
		conflict := clause.OnConflict{Columns: []clause.Column{{Name: "network_id"}, {Name: "node_id"}, {Name: "hour"}}, UpdateAll: true}
		if err := query.Create(ctx, transaction, &row, conflict); err != nil {
			return db.Translate(err)
		}
		return nil
	})
}

// traffic returns the hour buckets of a network since a time.
func (s store) traffic(ctx context.Context, networkID string, since time.Time) ([]record.NetworkPeerTraffic, error) {
	rows, err := query.Find[record.NetworkPeerTraffic](ctx, s.database.Cache, clause.Eq{Column: "network_id", Value: networkID}, clause.Gte{Column: "hour", Value: since})
	if err != nil {
		return nil, db.Translate(err)
	}
	return rows, nil
}

func (s store) pruneTraffic(ctx context.Context, before time.Time) error {
	if _, err := query.Delete[record.NetworkPeerTraffic](ctx, s.database.Cache, clause.Lt{Column: "hour", Value: before}); err != nil {
		return db.Translate(err)
	}
	return nil
}

func encodeSeed(seed []byte) string {
	return base64.StdEncoding.EncodeToString(seed)
}

func decodeSeed(text string) ([]byte, error) {
	seed, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, fmt.Errorf("decode node key: %w", err)
	}
	return seed, nil
}
