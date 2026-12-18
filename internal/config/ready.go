package config

// ReadyChecksDB reports whether /readyz should query the database. Set
// HCI_READY_CHECK_DB=0 to skip it: probes then never wake a database that
// suspends when idle. A database fault still shows as failed requests.
func ReadyChecksDB(getenv func(string) string) bool {
	return getenv("HCI_READY_CHECK_DB") != "0"
}
