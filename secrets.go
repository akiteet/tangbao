package main

import (
	"sync"
	"tangbao/internal/platform"
)

type secretStore = platform.SecretStore
type SecretStatus = platform.SecretStatus

// SecretsService wraps platform.SecretsService for the desktop host,
// exposing Get/Set/Delete/Status for native UI bindings while keeping bulk
// secret reads (lookupAll) unexported for internal provider resolution.
type SecretsService struct {
	dir     string
	service string
	keys    secretStore
	once    sync.Once
	impl    *platform.SecretsService
}

func (s *SecretsService) backend() *platform.SecretsService {
	s.once.Do(func() { s.impl = platform.NewSecretsService(s.dir, s.service, s.keys, writeAtomic) })
	return s.impl
}

func (s *SecretsService) lookup(name string) (string, error)    { return s.backend().Lookup(name) }
func (s *SecretsService) lookupAll() (map[string]string, error) { return s.backend().LookupAll() }
func (s *SecretsService) Get(name string) (string, error)       { return s.backend().Lookup(name) }
func (s *SecretsService) Status() (SecretStatus, error)         { return s.backend().Status() }
func (s *SecretsService) Set(provider, key string) error        { return s.backend().Set(provider, key) }
func (s *SecretsService) Delete(provider string) error          { return s.backend().Delete(provider) }
