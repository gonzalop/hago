package aws

import (
	"context"
	"strings"
	"testing"
)

func TestSendSQSRejectsNonAWSHost(t *testing.T) {
	s := &serviceSender{
		region: "us-east-1",
	}
	err := s.sendSQS(context.Background(), notifyCall{
		message: "hi",
		targets: []string{"http://127.0.0.1:8123/evil"},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid queue URL host") {
		t.Fatalf("expected invalid queue URL host error, got %v", err)
	}
	if !isAWSSQSHost("sqs.us-east-1.amazonaws.com") {
		t.Fatal("expected valid AWS SQS host to be accepted")
	}
	if isAWSSQSHost("sqs.evil.com") {
		t.Fatal("expected non-AWS host to be rejected")
	}
}
