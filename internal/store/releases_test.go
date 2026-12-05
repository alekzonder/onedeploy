package store

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
)

// releaseDoc is the example release with its subject replaced; another
// subject is another content, hence another digest.
func releaseDoc(t *testing.T, product, subject string) (*release.Release, []byte) {
	t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(data), "crafter", product)
	doc = strings.Replace(doc, `subject: "fix login redirect"`, `subject: "`+subject+`"`, 1)
	rel, err := release.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return rel, []byte(doc)
}

func TestAddReleaseNumbersPerProduct(t *testing.T) {
	s, _ := openTemp(t)
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	for i, c := range []struct{ product, subject string }{{"crafter", "a"}, {"crafter", "b"}, {"other", "a"}} {
		rel, doc := releaseDoc(t, c.product, c.subject)
		row, added, err := s.AddRelease(rel, doc, MadeByPush, "")
		if err != nil || !added {
			t.Fatalf("%d: %v added=%v", i, err, added)
		}
		want := map[int]int{0: 1, 1: 2, 2: 1}[i]
		if row.Number != want || row.Product != c.product || row.Status != "accepted" {
			t.Errorf("%d: %+v", i, row)
		}
		if row.Subject != c.subject || row.Digest != rel.Digest() || row.Revision != rel.Revision {
			t.Errorf("%d: %+v", i, row)
		}
		if !row.Received.Equal(clock) || !row.Created.Equal(rel.Created) || string(row.Doc) != string(doc) {
			t.Errorf("%d: times or doc: %+v", i, row)
		}
	}
	got, err := s.Release("crafter", 2)
	if err != nil || got == nil || got.Subject != "b" {
		t.Fatalf("Release: %+v %v", got, err)
	}
	if got, err := s.Release("crafter", 9); err != nil || got != nil {
		t.Fatalf("absent: %+v %v", got, err)
	}
	list, err := s.Releases("crafter", 0)
	if err != nil || len(list) != 2 || list[0].Number != 2 {
		t.Fatalf("Releases: %+v %v", list, err)
	}
	if list, _ := s.Releases("crafter", 1); len(list) != 1 || list[0].Number != 2 {
		t.Fatalf("limit: %+v", list)
	}
}

func TestAddReleaseIsIdempotentByDigest(t *testing.T) {
	s, _ := openTemp(t)
	rel, doc := releaseDoc(t, "crafter", "a")
	first, added, err := s.AddRelease(rel, doc, MadeByPush, "")
	if err != nil || !added {
		t.Fatal(err, added)
	}
	again, added, err := s.AddRelease(rel, doc, MadeByPush, "")
	if err != nil || added || again.Number != first.Number {
		t.Fatalf("again: %+v added=%v %v", again, added, err)
	}
}

func TestAddReleaseWithoutRevision(t *testing.T) {
	s, _ := openTemp(t)
	_, doc := releaseDoc(t, "crafter", "a")
	doc = []byte(strings.Replace(string(doc), "revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   #", "#", 1))
	rel, err := release.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	row, added, err := s.AddRelease(rel, doc, MadeByPush, "")
	if err != nil || !added || row.Revision != "" {
		t.Fatalf("%+v added=%v %v", row, added, err)
	}
	got, err := s.Release("crafter", row.Number)
	if err != nil || got == nil || got.Revision != "" {
		t.Fatalf("Release: %+v %v", got, err)
	}
}

func TestAddReleaseConcurrentSameDigest(t *testing.T) {
	s, _ := openTemp(t)
	rel, doc := releaseDoc(t, "crafter", "a")
	var wg sync.WaitGroup
	var mu sync.Mutex
	addedN := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row, added, err := s.AddRelease(rel, doc, MadeByPush, "")
			if err != nil || row.Number != 1 {
				t.Errorf("%+v %v", row, err)
			}
			if added {
				mu.Lock()
				addedN++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if addedN != 1 {
		t.Fatalf("added %d times", addedN)
	}
	if list, _ := s.Releases("crafter", 0); len(list) != 1 {
		t.Fatalf("%d rows", len(list))
	}
}

func TestSameRevisionOtherContentIsNewRelease(t *testing.T) {
	s, _ := openTemp(t)
	a, docA := releaseDoc(t, "crafter", "a")
	b, docB := releaseDoc(t, "crafter", "b")
	if a.Revision != b.Revision {
		t.Fatal("the test needs one commit")
	}
	r1, _, err := s.AddRelease(a, docA, MadeByPush, "")
	if err != nil {
		t.Fatal(err)
	}
	r2, added, err := s.AddRelease(b, docB, MadeByPush, "")
	if err != nil || !added || r2.Number != r1.Number+1 {
		t.Fatalf("%+v added=%v %v", r2, added, err)
	}
}

func TestRejectedReleaseIsNotLatest(t *testing.T) {
	s, _ := openTemp(t)
	if got, err := s.LatestRelease("crafter"); err != nil || got != nil {
		t.Fatalf("empty: %+v %v", got, err)
	}
	rel, doc := releaseDoc(t, "crafter", "a")
	if _, _, err := s.AddRelease(rel, doc, MadeByPush, ""); err != nil {
		t.Fatal(err)
	}
	for i, junk := range []string{"junk", "junk", "other junk"} { // one row per document
		rej, added, err := s.AddRejectedRelease("crafter", "release: bad", []byte(junk))
		if err != nil {
			t.Fatal(err)
		}
		want := map[int]int{0: 2, 1: 2, 2: 3}[i]
		if rej.Number != want || added != (i != 1) || rej.Status != "rejected" || rej.Reason != "release: bad" || len(rej.Digest) != 64 {
			t.Errorf("rejected %d: %+v %v", i, rej, added)
		}
	}
	latest, err := s.LatestRelease("crafter")
	if err != nil || latest == nil || latest.Number != 1 {
		t.Fatalf("latest: %+v %v", latest, err)
	}
	if list, _ := s.Releases("crafter", 0); len(list) != 3 || list[0].Status != "rejected" {
		t.Fatalf("list: %+v", list)
	}
	rel2, doc2 := releaseDoc(t, "crafter", "b")
	row, _, err := s.AddRelease(rel2, doc2, MadeByPush, "")
	if err != nil || row.Number != 4 {
		t.Fatalf("after rejected: %+v %v", row, err)
	}
}

func TestRejectedDocumentIsKeptByteForByte(t *testing.T) {
	s, _ := openTemp(t)
	doc := []byte("format: 1\r\nproduct: \xff\xfe bad\x00tail\r\n\x80")
	row, _, err := s.AddRejectedRelease("crafter", "release: bad", doc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Release("crafter", row.Number)
	if err != nil || got == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if string(got.Doc) != string(doc) {
		t.Fatalf("document changed:\n got %q\nwant %q", got.Doc, doc)
	}
}

func TestAddReleaseRecordsWhoMadeIt(t *testing.T) {
	s, _ := openTemp(t)
	rel, doc := releaseDoc(t, "crafter", "a")
	row, added, err := s.AddRelease(rel, doc, MadeByCreate, "alice")
	if err != nil || !added || row.MadeBy != MadeByCreate || row.By != "alice" {
		t.Fatalf("%+v added=%v %v", row, added, err)
	}
	got, err := s.Release("crafter", row.Number)
	if err != nil || got == nil || got.MadeBy != MadeByCreate || got.By != "alice" {
		t.Fatalf("Release: %+v %v", got, err)
	}
	list, err := s.Releases("crafter", 0)
	if err != nil || len(list) != 1 || list[0].MadeBy != MadeByCreate || list[0].By != "alice" {
		t.Fatalf("Releases: %+v %v", list, err)
	}
	// The master's own release has no token.
	rel2, doc2 := releaseDoc(t, "crafter", "b")
	row2, _, err := s.AddRelease(rel2, doc2, MadeByReport, "")
	if err != nil || row2.MadeBy != MadeByReport || row2.By != "" {
		t.Fatalf("%+v %v", row2, err)
	}
}
