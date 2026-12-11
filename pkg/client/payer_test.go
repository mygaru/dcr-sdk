package client

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	base "github.com/mygaru/dcr-sdk/gen/base1"
)

func TestValidateRulePayerAcceptsSpaOrPi(t *testing.T) {
	for name, rule := range map[string]*base.ReportRequest_Rule{
		"spa": {Payer: &base.ReportRequest_Rule_Spa{Spa: "coca-cola"}},
		"pi":  {Payer: &base.ReportRequest_Rule_Pi{Pi: uuid.NewString()}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateRulePayer(rule); err != nil {
				t.Fatalf("validateRulePayer() error: %v", err)
			}
		})
	}
}

func TestValidateRulePayerRequiresOne(t *testing.T) {
	for name, rule := range map[string]*base.ReportRequest_Rule{
		"none":      {},
		"empty spa": {Payer: &base.ReportRequest_Rule_Spa{}},
		"empty pi":  {Payer: &base.ReportRequest_Rule_Pi{}},
		// an all-zero PI is unset, not partner zero
		"all-zero pi": {Payer: &base.ReportRequest_Rule_Pi{Pi: uuid.Nil.String()}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateRulePayer(rule); !errors.Is(err, ErrorPayerRequired) {
				t.Fatalf("expected ErrorPayerRequired, got %v", err)
			}
		})
	}
}

func TestValidateRulePayerRejectsMalformedPi(t *testing.T) {
	// A PI that is not a UUID must not be sent: billing the wrong partner is
	// worse than failing the call.
	err := validateRulePayer(&base.ReportRequest_Rule{Payer: &base.ReportRequest_Rule_Pi{Pi: "not-a-uuid"}})
	if err == nil || errors.Is(err, ErrorPayerRequired) {
		t.Fatalf("expected a parse error for a malformed pi, got %v", err)
	}
}

func TestValidateReportRulePayersChecksEveryRule(t *testing.T) {
	err := validateReportRulePayers([]*base.ReportRequest_Rule{
		{Payer: &base.ReportRequest_Rule_Spa{Spa: "coca-cola"}},
		{},
	})
	if !errors.Is(err, ErrorPayerRequired) {
		t.Fatalf("expected ErrorPayerRequired for the second rule, got %v", err)
	}
}
