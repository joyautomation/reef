package builder

import (
	"context"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/store"
)

const claimsSite = "reef: 1\nsite: {id: x}\ndevices:\n  sw1: {kind: switch, in: p, unverified: \"nobody looked\"}\n"

// linkWS says of site.yaml that it is a link.
type linkWS struct{ *memWS }

func (w linkWS) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	d, err := w.memWS.Diff(ctx, from, to)
	for i := range d {
		d[i].NotPlain = d[i].Path == "site.yaml"
	}
	return d, err
}

// The apply on the builder itself gets a link under a name that restarts.
func TestTheApplyKnowsALink(t *testing.T) {
	for _, link := range []bool{false, true} {
		e, _ := svcSetup(t, "echo '# x' >> site.yaml\necho '@cost 0.10'\n")
		e.ws.commitOnMain(map[string]string{"site.yaml": claimsSite})
		if link {
			e.b.WS = linkWS{e.ws}
		}
		id := e.create("x", "")
		e.step()
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		e.steps()
		e.want(id, store.Applied)
		got := e.ap.calls[len(e.ap.calls)-1].Changed
		if _, root := reconcile.Touches(got, "lift"); root != link {
			t.Errorf("a link: %v, and the apply is told %v", link, got)
		}
	}
}
