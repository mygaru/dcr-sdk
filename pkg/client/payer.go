package client

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	base "github.com/mygaru/dcr-sdk/gen/base1"
)

// ErrorPayerRequired is returned when a report rule names no payer: neither an
// SPA nor a PI.
var ErrorPayerRequired = errors.New("report rule payer is required: set spa or pi")

// validateRulePayer checks that a report rule names exactly one payer.
//
// The payer is a oneof, so protobuf itself keeps it to one of the two; what is
// left to check is that it is set and not empty. An SPA is the SGW's own id and
// is resolved by the cloud; a PI is a myGaru Partner ID and must be a UUID.
func validateRulePayer(rule *base.ReportRequest_Rule) error {
	switch payer := rule.GetPayer().(type) {
	case *base.ReportRequest_Rule_Spa:
		if payer.Spa == "" {
			return ErrorPayerRequired
		}
		return nil
	case *base.ReportRequest_Rule_Pi:
		parsed, err := uuid.Parse(payer.Pi)
		if err != nil {
			if payer.Pi == "" {
				return ErrorPayerRequired
			}
			return fmt.Errorf("pi %q is not a uuid: %w", payer.Pi, err)
		}
		if parsed == uuid.Nil {
			return ErrorPayerRequired
		}
		return nil
	default:
		return ErrorPayerRequired
	}
}

// validateReportRulePayers checks the payer of every report rule. A request
// with one rule lacking a payer is refused whole, so it is never part-billed.
func validateReportRulePayers(rules []*base.ReportRequest_Rule) error {
	for i, rule := range rules {
		if rule == nil {
			return fmt.Errorf("report rule %d must not be nil", i)
		}
		if err := validateRulePayer(rule); err != nil {
			return fmt.Errorf("report rule %d: %w", i, err)
		}
	}
	return nil
}
