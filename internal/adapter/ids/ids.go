// Package ids makes berth's IDs: UUIDv7, which sort by creation time.
package ids

import "uuid"

// V7 makes UUIDv7 IDs.
type V7 struct{}

func (V7) New() string { return uuid.NewV7().String() }
