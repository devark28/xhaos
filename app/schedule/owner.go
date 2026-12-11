package schedule

import "fmt"

// Owner is the small read/delete surface bound to the authenticated page.
// Internal scheduler methods are deliberately not exposed as RPCs.
type Owner struct{ s *Service }

func (s *Service) Owner() *Owner { return &Owner{s: s} }
func (o *Owner) check(ws string) error {
	if o.s.Unlocked != nil && !o.s.Unlocked(ws) {
		return fmt.Errorf("workspace locked: sign in first")
	}
	return nil
}
func (o *Owner) List(ws string, supervisor int64) ([]Schedule, error) {
	if err := o.check(ws); err != nil {
		return nil, err
	}
	return o.s.List(ws, supervisor)
}
func (o *Owner) Delete(ws string, supervisor, id int64) error {
	if err := o.check(ws); err != nil {
		return err
	}
	return o.s.Delete(ws, supervisor, id)
}
