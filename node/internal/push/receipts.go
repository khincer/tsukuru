package push

import (
	"context"
	"encoding/json"
)

const (
	receiptsPath    = "/--/api/v2/push/getReceipts"
	maxReceiptBatch = 1000
)

// Receipt is Expo's delivery outcome for one ticket id.
type Receipt struct {
	Status string // "ok" or "error"
	Error  string // fixed error code, set when Status is "error"
}

// DeviceNotRegistered reports that Expo no longer knows the device.
func (r Receipt) DeviceNotRegistered() bool { return r.Error == errDeviceNotRegistered }

// Receipts asks for the receipts of ids, at most 1000 per request. Ids Expo
// has no receipt for yet are absent from the result. A failed batch is
// skipped and the first failure is returned alongside the receipts that did
// arrive.
func (c *Client) Receipts(ctx context.Context, ids []string) (map[string]Receipt, error) {
	out := make(map[string]Receipt, len(ids))
	var first error
	for start := 0; start < len(ids); start += maxReceiptBatch {
		end := min(start+maxReceiptBatch, len(ids))
		body, err := json.Marshal(map[string][]string{"ids": ids[start:end]})
		if err == nil {
			var data []byte
			data, err = c.post(ctx, receiptsPath, body)
			if err == nil {
				err = decodeReceipts(data, out)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if first == nil {
				first = err
			}
		}
	}
	return out, first
}

func decodeReceipts(data []byte, out map[string]Receipt) error {
	var resp struct {
		Data map[string]wireTicket `json:"data"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || resp.Data == nil {
		return ErrBadResponse
	}
	for id, w := range resp.Data {
		t := foldTicket(w)
		out[id] = Receipt{Status: t.Status, Error: t.Error}
	}
	return nil
}
