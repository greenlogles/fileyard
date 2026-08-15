package thumb

import (
	"bytes"
	"fmt"
	"io"
)

// limitedBuffer accumulates bytes up to a ceiling and then fails, so a
// pathological source cannot be buffered into an out-of-memory condition while
// the pixel-count guard is still waiting on the header.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
	err error
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.buf.Len()+len(p) > b.max {
		b.err = fmt.Errorf("%w: source exceeds %d bytes", ErrTooLarge, b.max)
		return 0, b.err
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Reader() io.Reader { return bytes.NewReader(b.buf.Bytes()) }
