package swarm

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// utf8Cut cuts before a sequence that isn't whole at max, and anywhere
// else at max.
func TestUTF8Cut(t *testing.T) {
	for _, tt := range []struct {
		b     string
		limit int
		want  int
	}{
		{"abcdef", 4, 4},
		{"abcdef", 10, 6},
		{"ab€cd", 3, 2}, // € is three bytes, at 2 to 5.
		{"ab€cd", 4, 2},
		{"ab€cd", 5, 5},
		{"a😀", 4, 1}, // 😀 is four bytes, at 1 to 5.
		{"a😀", 5, 5},
		{"a\xff\xfe\xfdb", 3, 3}, // invalid bytes count as whole.
		{"", 0, 0},
	} {
		if got := utf8Cut([]byte(tt.b), tt.limit); got != tt.want {
			t.Errorf("utf8Cut(%q, %d) = %d, want %d", tt.b, tt.limit, got, tt.want)
		}
	}
}

// collector records the items that a chunker sends.
type collector struct {
	mu    sync.Mutex
	items []string
}

func (c *collector) send(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = append(c.items, s)
	return nil
}

// Items are at most the size, never cut inside a UTF-8 sequence, and,
// joined, the output; what waits is sent at the period, and at the end.
func TestChunker(t *testing.T) {
	var col collector
	c := newChunker(col.send, 8, time.Hour)
	in := strings.Repeat("ab€😀c", 50)
	for i := 0; i < len(in); i += 5 {
		if _, err := c.Write([]byte(in[i:min(i+5, len(in))])); err != nil {
			t.Fatal(err)
		}
	}
	c.close()
	if got := strings.Join(col.items, ""); got != in {
		t.Fatalf("the items join into %q, want %q", got, in)
	}
	for _, item := range col.items {
		if len(item) > 8 || !utf8.ValidString(item) {
			t.Errorf("the item %q is over 8 bytes, or cuts a sequence", item)
		}
	}

	// A partial line goes at the period, up to its last whole sequence.
	col = collector{}
	c = newChunker(col.send, 16<<10, 20*time.Millisecond)
	defer c.close()
	if _, err := c.Write([]byte("Creating service hello_web €\xe2\x82")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		col.mu.Lock()
		n := len(col.items)
		col.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was sent at the period")
		}
		time.Sleep(5 * time.Millisecond)
	}
	col.mu.Lock()
	defer col.mu.Unlock()
	if col.items[0] != "Creating service hello_web €" {
		t.Errorf("the period sent %q", col.items[0])
	}
}

// Output that JSON escapes, such as control characters, is sent in
// pieces whose JSON stays under the protocol's limit.
func TestChunkerEscapes(t *testing.T) {
	var col collector
	c := newChunker(col.send, DefaultChunkBytes, time.Hour)
	in := strings.Repeat("\x01", DefaultChunkBytes)
	if _, err := c.Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	c.close()
	if got := strings.Join(col.items, ""); got != in {
		t.Fatal("the items don't join into the output")
	}
	for _, item := range col.items {
		if enc, _ := json.Marshal(item); len(enc) > maxItemJSON {
			t.Errorf("an item's JSON is %d bytes, over %d", len(enc), maxItemJSON)
		}
	}
}
