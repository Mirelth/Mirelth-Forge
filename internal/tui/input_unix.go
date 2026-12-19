//go:build !windows

package tui

import (
	"context"
	"os"
)

func startInputReader(ctx context.Context, _ int, msgCh chan<- tuiMsg) {
	buf := make([]byte, 4096)
	var leftover []byte
	for {
		n, rerr := os.Stdin.Read(buf)
		if n > 0 {
			combined := append(leftover, buf[:n]...)
			if text, partial, isPaste := detectPasteBurst(combined, leftover); isPaste {
				// Terminals without bracketed-paste support deliver a paste as
				// one raw burst. Insert it verbatim so pasted newlines cannot
				// submit the prompt or fire shortcuts; an incomplete trailing
				// UTF-8 rune is carried into the next read.
				select {
				case msgCh <- keyBatchMsg{events: []KeyEvent{{Kind: KeyPaste, Text: text}}}:
				case <-ctx.Done():
					return
				}
				leftover = partial
			} else {
				evs, rem := ParseKeys(combined)
				leftover = rem
				if len(evs) > 0 {
					select {
					case msgCh <- keyBatchMsg{events: evs}:
					case <-ctx.Done():
						return
					}
				}
			}
		}
		if rerr != nil {
			return
		}
	}
}
