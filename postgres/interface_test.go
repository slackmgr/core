package postgres_test

import (
	"github.com/slackmgr/core/manager"
	"github.com/slackmgr/core/postgres"
)

// This package must not depend on manager, so the check that the client implements its database interface is here.
var _ manager.DB = (*postgres.Client)(nil)
