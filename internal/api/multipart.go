package api

import (
	"context"
	"fmt"
	"strconv"
)

const partLimit = 8 << 20

type partReceipt struct {
	Part int    `json:"part"`
	ETag string `json:"etag"`
}

func (c *Client) multipartUpload(ctx context.Context, path string, data []byte, progress func(int64, int64)) (string, error) {
	var session struct {
		Token, ID string
		PartSize  int
	}
	if err := c.request(ctx, "POST", path+"/init", map[string]int{"size": len(data)}, &session); err != nil {
		return "", err
	}
	if session.Token == "" {
		return "", fmt.Errorf("api: missing upload token")
	}
	finished := false
	defer func() {
		if !finished {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultTimeout)
			defer cancel()
			_ = c.request(cleanup, "POST", path+"/abort", map[string]string{"token": session.Token}, nil)
		}
	}()
	size := session.PartSize
	if session.ID == "" || size < 1 || size > partLimit || (len(data)-1)/size >= 10000 {
		return "", fmt.Errorf("api: invalid multipart session")
	}
	var parts []partReceipt
	for start := 0; start < len(data); start += size {
		n := len(parts) + 1
		end := min(start+size, len(data))
		var receipt partReceipt
		fields := map[string]string{"token": session.Token, "part": strconv.Itoa(n)}
		if err := c.sendBlob(ctx, path+"/part", data[start:end], fields, nil, &receipt); err != nil {
			return "", err
		}
		if receipt.Part != n || receipt.ETag == "" {
			return "", fmt.Errorf("api: invalid receipt for part %d", n)
		}
		parts = append(parts, receipt)
		if progress != nil {
			progress(int64(end), int64(len(data)))
		}
	}
	var out struct{ ID string }
	if err := c.request(ctx, "POST", path+"/complete", map[string]any{"token": session.Token, "parts": parts}, &out); err != nil {
		return "", err
	}
	if out.ID != session.ID {
		return "", fmt.Errorf("api: unexpected completed blob ID")
	}
	finished = true
	return out.ID, nil
}
