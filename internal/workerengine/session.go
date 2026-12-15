package workerengine

import "errors"

// SessionFile is the identity published by bean worker pair.
const SessionFile = "worker.json"

var errWorkerSession = errors.New("could not read private worker session")
