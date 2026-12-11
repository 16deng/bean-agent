//go:build !linux

package followlocal

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/store/postgres"
)

func Listen(context.Context, string, *postgres.Store, *postgres.FollowObserver, string) (func(), error) {
	return nil, errors.New("BEAN_FOLLOW_SOCKET requires Linux peer credentials")
}

func Attach(context.Context, string, string) error {
	return errors.New("BEAN_FOLLOW_SOCKET requires Linux peer credentials")
}
