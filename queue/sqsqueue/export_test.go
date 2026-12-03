package sqsqueue

import (
	"context"
	"strings"
)

// CreateQueue creates the queue named name, a FIFO queue if name ends in
// .fifo, for tests against an emulator.
func (d *Driver) CreateQueue(ctx context.Context, name string) error {
	in := map[string]any{"QueueName": name}
	if strings.HasSuffix(name, ".fifo") {
		in["Attributes"] = map[string]string{"FifoQueue": "true"}
	}

	return d.call(ctx, "CreateQueue", in, nil)
}
