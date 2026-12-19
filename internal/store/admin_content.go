package store

import "errors"

// AdminContent is the active copy template, stored independently of delivered jobs.
type AdminContent struct {
	Revision     uint64 `json:"revision"`
	Prompt       string `json:"prompt"`
	Skill        string `json:"skill"`
	InputFolder  string `json:"input_folder"`
	OutputFolder string `json:"output_folder"`
}

var ErrAdminContentConflict = errors.New("admin content changed")

func (s *QueueStore) AdminContent() AdminContent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.AdminContent
}

func (s *QueueStore) SaveAdminContent(next AdminContent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.state.AdminContent
	if next.Revision != previous.Revision {
		return ErrAdminContentConflict
	}
	next.Revision++
	s.state.AdminContent = next
	if err := s.saveLocked(); err != nil {
		s.state.AdminContent = previous
		return err
	}
	return nil
}
