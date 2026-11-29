//go:build !linux && !darwin && !freebsd

package service

type serviceIdentityOwnership struct{}

func loadServiceIdentityOwnership() (serviceIdentityOwnership, error) {
	return serviceIdentityOwnership{}, nil
}

func removeServiceIdentity(serviceIdentityOwnership) error {
	return nil
}
