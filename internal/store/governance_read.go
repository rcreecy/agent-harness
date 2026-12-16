package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"agent-harness/internal/idag"
)

type GovernanceReadInput struct {
	RequestID string   `json:"request_id"`
	Purpose   string   `json:"purpose"`
	Scope     []string `json:"scope"`
	AfterRule string   `json:"after_rule"`
	Limit     int      `json:"limit"`
}

type GovernanceView struct {
	Mission           string               `json:"mission_id"`
	State             string               `json:"state"`
	Head              int64                `json:"current_head"`
	OperationalImpact string               `json:"operational_impact"`
	Current           []governanceRevision `json:"current,omitempty"`
	NextAfterRule     string               `json:"next_after_rule,omitempty"`
	Choices           []string             `json:"choices,omitempty"`
	History           *governanceHistory   `json:"history,omitempty"`
}

type governanceHistory struct {
	Request     string             `json:"request_id"`
	Disposition string             `json:"disposition"`
	Digest      string             `json:"preview_sha256"`
	Preview     idag.Preview       `json:"preview"`
	Notice      *idag.Notice       `json:"notice,omitempty"`
	Receipt     *governanceReceipt `json:"receipt,omitempty"`
}

// CoordinatorGovernance is observational and independent of TaskNeighborhood.
func (s *Store) CoordinatorGovernance(grant CoordinatorGrant, in GovernanceReadInput) (GovernanceView, error) {
	if in.Limit == 0 {
		in.Limit = 8
	}
	if in.Limit < 1 || in.Limit > maxGovernanceRules || in.AfterRule != "" && !idag.ID(in.AfterRule) ||
		in.Purpose != "" && !idag.ID(in.Purpose) || len(in.Scope) > 8 || slices.ContainsFunc(in.Scope, func(scope string) bool { return !idag.ID(scope) }) ||
		(in.Purpose == "") != (len(in.Scope) == 0) ||
		in.RequestID != "" && (!idag.ID(in.RequestID) || in.Purpose != "" || in.AfterRule != "" || in.Limit != 8) {
		return GovernanceView{}, errors.New("invalid governance read arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return GovernanceView{}, err
	}
	defer tx.Rollback()
	if err := governanceBinding(tx, grant, false); err != nil {
		return GovernanceView{}, err
	}
	view, err := readGovernanceView(ctx, tx, grant, in, time.Now().UTC())
	if err != nil {
		return GovernanceView{}, err
	}
	if err := tx.Rollback(); err != nil {
		return GovernanceView{}, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return GovernanceView{}, err
	}
	return view, nil
}

func readGovernanceView(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, in GovernanceReadInput, now time.Time) (GovernanceView, error) {
	head, found, err := governanceScope(ctx, tx, grant)
	if err != nil {
		return GovernanceView{}, err
	}
	view := GovernanceView{Mission: grant.MissionID, State: "UNENROLLED", Head: head, OperationalImpact: "UNAVAILABLE"}
	if in.RequestID != "" {
		return governanceHistoryView(ctx, tx, grant, in.RequestID, view, now)
	}
	records, err := governanceHeads(ctx, tx, grant)
	if err != nil {
		return GovernanceView{}, err
	}
	if !found {
		return view, nil
	}
	view.State = "SIMULATION"
	if head == 0 {
		view.State = "EMPTY_SIMULATION"
	}
	truncated := false
	for _, record := range records {
		if record.Rule.State != idag.Active || record.Rule.ID <= in.AfterRule ||
			in.Purpose != "" && len(idag.Discover([]idag.Rule{record.Rule}, in.Purpose, in.Scope)) == 0 {
			continue
		}
		if truncated || len(view.Current) == in.Limit || len(Marshal(view))+len(Marshal(record)) > 15800 {
			truncated = true
			continue
		}
		view.Current = append(view.Current, record)
	}
	if truncated {
		view.NextAfterRule = view.Current[len(view.Current)-1].Rule.ID
	}
	if in.Purpose != "" && len(view.Current) > 0 {
		view.Choices = []string{"KEEP", "NARROW", "REPLACE", "RETIRE"}
	}
	return view, nil
}

func governanceHistoryView(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, request string, view GovernanceView, now time.Time) (GovernanceView, error) {
	item, err := readGovernanceProposal(ctx, tx, grant, request)
	if errors.Is(err, sql.ErrNoRows) {
		return GovernanceView{}, errors.New("governance request is unavailable in the granted mission")
	}
	if err != nil {
		return GovernanceView{}, err
	}
	history := governanceHistory{Request: request, Disposition: "PROPOSED", Digest: item.digest, Preview: item.preview}
	if item.notice.Status != "" {
		history.Notice = &item.notice
	}
	receipt, _, err := readGovernanceReceipt(ctx, tx, grant, request, item)
	if err == nil {
		history.Receipt, history.Disposition = &receipt, receipt.Disposition
	} else if !errors.Is(err, sql.ErrNoRows) {
		return GovernanceView{}, err
	} else {
		epoch, err := governanceEpoch(ctx, tx)
		if err != nil {
			return GovernanceView{}, err
		}
		switch {
		case !now.Before(item.preview.Proposal.Expires):
			history.Disposition = "EXPIRED"
		case epoch != item.preview.Epoch || grant.Version != item.preview.GrantVersion || view.Head != item.preview.Proposal.Head:
			history.Disposition = "INVALIDATED"
		case item.notice.Status == "CANCELLED":
			history.Disposition = "CANCELLED"
		}
	}
	view.State, view.History = "HISTORY", &history
	return view, nil
}
