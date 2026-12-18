package engine

import (
	"sync"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// Notice is one of the service's live notices, as it emitted it: the view's
// event name and its payload. pkg/engine serves them as (*Local).LocalEvents
// (docs/adr/014-desktop-engine-migration.md).
type Notice struct {
	Name string
	Data any
}

// notices fans the service's live notices out to every subscription. A
// subscription whose buffer is full falls behind and stops receiving,
// rather than holding up the service, which emits from whatever goroutine
// changed something.
type notices struct {
	mu          sync.Mutex
	subscribers map[*Subscription]struct{}
}

func (hub *notices) publish(name string, data any) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for subscription := range hub.subscribers {
		select {
		case subscription.notices <- Notice{Name: name, Data: data}:
		default:
			delete(hub.subscribers, subscription)
			close(subscription.behind)
		}
	}
}

// Subscription receives the service's live notices from when it was made.
type Subscription struct {
	hub     *notices
	notices chan Notice
	// behind is closed once the subscription fell behind and was dropped.
	behind chan struct{}
	once   sync.Once
}

// Subscribe receives the service's live notices from now, keeping up to
// buffer of them for a reader that is busy.
func (engine *Engine) Subscribe(buffer int) *Subscription {
	subscription := &Subscription{hub: engine.notices, notices: make(chan Notice, max(buffer, 1)), behind: make(chan struct{})}
	engine.notices.mu.Lock()
	defer engine.notices.mu.Unlock()
	engine.notices.subscribers[subscription] = struct{}{}
	return subscription
}

// Notices are the notices received, in the order the service emitted them.
func (subscription *Subscription) Notices() <-chan Notice { return subscription.notices }

// Behind is closed once a notice could not be kept: the subscription
// receives nothing more, and its reader has missed some.
func (subscription *Subscription) Behind() <-chan struct{} { return subscription.behind }

// Close stops the subscription. Closing it again does nothing.
func (subscription *Subscription) Close() {
	subscription.once.Do(func() {
		subscription.hub.mu.Lock()
		defer subscription.hub.mu.Unlock()
		delete(subscription.hub.subscribers, subscription)
	})
}

// newNotices is a hub that receives service's live notices.
func newNotices(service *app.Service) *notices {
	hub := &notices{subscribers: make(map[*Subscription]struct{})}
	app.AddEmitter(service, hub.publish)
	return hub
}

// Capabilities are the product an engine reports and every capability
// registered in its build.
type Capabilities struct {
	Product extension.Product
	// Inkuna says the product is Inkuna itself rather than one built on it.
	Inkuna       bool
	Capabilities []Capability
}

// Capability is one capability an extension, or Inkuna, registered.
type Capability struct {
	ID        string
	Label     string
	Extension string
}

// Capabilities reads what the engine's build reports, which it knows before
// it starts.
func (engine *Engine) Capabilities() Capabilities {
	view := app.CapabilitiesOf(engine.service)
	capabilities := Capabilities{
		Product:      extension.Product{Name: view.Product.Name, Version: view.Product.Version},
		Inkuna:       view.Product.Inkuna,
		Capabilities: make([]Capability, 0, len(view.Capabilities)),
	}
	for _, capability := range view.Capabilities {
		capabilities.Capabilities = append(capabilities.Capabilities, Capability{ID: capability.ID, Label: capability.Label, Extension: capability.Extension})
	}
	return capabilities
}

// InstanceID names the engine's data directory, the same for every launch
// on it, so a second desktop launch on the directory finds the first.
func (engine *Engine) InstanceID() string {
	return app.InstanceID(engine.service)
}
