package engine

import (
	"testing"
)

// publish sends a notice through the service's emitter, as the service
// does, by way of the hub the engine added to it.
func publish(engine *Engine, name string, data any) { engine.notices.publish(name, data) }

// Every subscription gets the notices from when it subscribed, in order;
// one that cannot keep a notice falls behind and gets no more, without
// holding up the others or the service.
func TestNoticesReachEverySubscriptionAndOneThatFallsBehindIsDropped(t *testing.T) {
	t.Parallel()
	engine, err := New(isolated(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close(t.Context()) })
	publish(engine, "inkuna:runs", "before")
	roomy := engine.Subscribe(8)
	defer roomy.Close()
	tight := engine.Subscribe(1)
	defer tight.Close()
	publish(engine, "inkuna:runs", "run-1")
	publish(engine, "inkuna:usage", "run-1")
	for _, want := range []Notice{{"inkuna:runs", "run-1"}, {"inkuna:usage", "run-1"}} {
		select {
		case got := <-roomy.Notices():
			if got != want {
				t.Fatalf("the roomy subscription got %+v, want %+v", got, want)
			}
		default:
			t.Fatalf("the roomy subscription has no %+v", want)
		}
	}
	select {
	case <-tight.Behind():
	default:
		t.Fatal("a subscription that could not keep a notice did not fall behind")
	}
	if got := <-tight.Notices(); got != (Notice{"inkuna:runs", "run-1"}) {
		t.Fatalf("the tight subscription kept %+v, want the first notice", got)
	}
	publish(engine, "inkuna:config", "")
	select {
	case got := <-tight.Notices():
		t.Fatalf("a subscription that fell behind got %+v", got)
	default:
	}
	if got := <-roomy.Notices(); got != (Notice{"inkuna:config", ""}) {
		t.Fatalf("the roomy subscription got %+v, want the config notice", got)
	}
	roomy.Close()
	roomy.Close()
	publish(engine, "inkuna:config", "")
	select {
	case got := <-roomy.Notices():
		t.Fatalf("a closed subscription got %+v", got)
	default:
	}
}

// What the engine reports before it starts: its product, its capabilities,
// and an instance ID that is the same for every engine on the data
// directory and differs between directories.
func TestTheEngineReportsItsProductAndInstanceBeforeItStarts(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	first, err := New(isolated(t, dataDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(t.Context()) })
	capabilities := first.Capabilities()
	if capabilities.Product.Name == "" || !capabilities.Inkuna {
		t.Fatalf("the capabilities = %+v, want Inkuna's own product", capabilities)
	}
	again, err := New(isolated(t, dataDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close(t.Context()) })
	other, err := New(isolated(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close(t.Context()) })
	if first.InstanceID() == "" || first.InstanceID() != again.InstanceID() || first.InstanceID() == other.InstanceID() {
		t.Fatalf("instance IDs %q, %q, %q: want the data directory's", first.InstanceID(), again.InstanceID(), other.InstanceID())
	}
}
