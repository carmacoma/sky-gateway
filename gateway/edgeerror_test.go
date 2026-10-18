package main

import (
	"context"
	"strings"
	"testing"
)

// What an edge network's "Access Denied" page looks like: the markup is entity-escaped and the reference is at the end, past the first
// 200 bytes (which is where the log used to stop).
const edgeDenied = `<HTML><HEAD>
<TITLE>Access Denied</TITLE>
</HEAD><BODY>
<H1>Access Denied</H1>
 
You don't have permission to access "http&#58;&#47;&#47;api&#46;beta&#46;tab&#46;com&#46;au&#47;v1&#47;tab&#45;info&#45;service&#47;racing&#47;dates&#47;&#63;jurisdiction&#61;NSW" on this server.<P>
Reference&#32;&#35;18&#46;2a3b4c5d&#46;1760493600&#46;1b2c3d4e
<P>https&#58;&#47;&#47;errors&#46;edgesuite&#46;net&#47;18&#46;2a3b4c5d&#46;1760493600&#46;1b2c3d4e</P>
</BODY></HTML>
`

func TestDescribeErrorBodyKeepsTheEdgeReference(t *testing.T) {
	got := describeErrorBody([]byte(edgeDenied))
	if got != "Access Denied (edge reference #18.2a3b4c5d.1760493600.1b2c3d4e)" {
		t.Fatalf("got %q", got)
	}
	if len(edgeDenied) < 400 {
		t.Fatal("the test page should be longer than the 200 bytes the log used to keep")
	}
}

func TestDescribeErrorBodyWithoutAReferenceGivesTheText(t *testing.T) {
	got := describeErrorBody([]byte("<html><head><title>Blocked</title></head><body><h1>Nope</h1><p>Try later.</p></body></html>"))
	if !strings.HasPrefix(got, "Blocked (no reference on the page: ") || !strings.Contains(got, "Nope Try later.") {
		t.Fatalf("got %q", got)
	}
	if got := describeErrorBody([]byte("<HTML>no title or reference</HTML>")); !strings.HasPrefix(got, "HTML error page (no reference") {
		t.Fatalf("got %q", got)
	}
}

func TestDescribeErrorBodyLeavesOtherErrorsAlone(t *testing.T) {
	if got := describeErrorBody([]byte(`  {"message":"query.jurisdiction should be NSW"} `)); got != `{"message":"query.jurisdiction should be NSW"}` {
		t.Fatalf("a JSON error is its text: %q", got)
	}
	if got := describeErrorBody(nil); got != "" {
		t.Fatalf("an empty body is empty: %q", got)
	}
	long := strings.Repeat("x", 500)
	if got := describeErrorBody([]byte(long)); len(got) != 200 {
		t.Fatalf("a long plain body is cut at 200 bytes: %d", len(got))
	}
}

// The gateway's error for a 403 from the edge carries the reference, so the "TAB calls paused ... after:" log line has it.
func TestGatewayErrorCarriesTheEdgeReference(t *testing.T) {
	f := newFakeTAB(t)
	f.mu.Lock()
	f.status, f.errBody = 403, edgeDenied
	f.mu.Unlock()
	g := testGateway(t, f)
	_, err := g.Get(context.Background(), tabOf(g).root+today()+"/meetings", 0, false)
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden: Access Denied (edge reference #18.2a3b4c5d.1760493600.1b2c3d4e)") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "&#") {
		t.Fatalf("the escaped markup is not in the message: %v", err)
	}
}
