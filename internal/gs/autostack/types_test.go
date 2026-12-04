package autostack

import (
	"context"
	"strconv"
)

// stubClient records CreateReview/AbandonReview/PostReviewComment calls for assertions.
type stubClient struct {
	created   []CreateReviewRequest
	abandoned []string
	comments  []stubComment // recorded PostReviewComment calls
	nextNum   int
	failOn    int // 1-based create index to fail at, 0 = never
}

var _ ReviewClient = (*stubClient)(nil)

type stubComment struct {
	ReviewID string
	Body     string
}

func (s *stubClient) CreateReview(_ context.Context, req CreateReviewRequest) (CreateReviewResult, error) {
	s.created = append(s.created, req)
	if s.failOn != 0 && len(s.created) == s.failOn {
		return CreateReviewResult{}, context.Canceled
	}
	s.nextNum++
	return CreateReviewResult{ReviewID: "R" + strconv.Itoa(s.nextNum)}, nil
}
func (s *stubClient) AbandonReview(_ context.Context, _, reviewID, _ string) error {
	s.abandoned = append(s.abandoned, reviewID)
	return nil
}
func (s *stubClient) PostReviewComment(_ context.Context, _, reviewID, body string) error {
	s.comments = append(s.comments, stubComment{ReviewID: reviewID, Body: body})
	return nil
}
