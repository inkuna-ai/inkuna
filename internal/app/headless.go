package app

import "github.com/inkuna-ai/inkuna/internal/storage"

// StoreOf is the service's store, for pkg/engine's reads
// (docs/adr/012-engine-on-local.md), or the error that kept the service
// from starting. It is a function, not a method, so Wails, which binds
// every exported method of Service, does not offer it to the view.
func StoreOf(service *Service) (*storage.Store, error) {
	if err := service.ready(); err != nil {
		return nil, err
	}
	return service.store, nil
}
