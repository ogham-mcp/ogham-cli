package sidecar

// CLIToolArgs lists, for every Python tool the cmd/ package calls on the
// sidecar by name, the argument names it may send (TBU-319).
//
// Both ends are checked against this one table: cmd/sidecar_args_test.go
// asserts the CLI never builds an argument outside it, and TestLiveSidecar
// asserts every name here is in the real server's input schema. A tool
// argument the server does not declare fails the whole call
// ("Unexpected keyword argument"), which is how `--profile` broke store,
// list and search over --sidecar: the profile goes through OGHAM_PROFILE
// on the sidecar's environment instead, see connectSidecarWithProfile.
var CLIToolArgs = map[string][]string{
	"export_profile":       {"format"},
	"health_check":         {},
	"hybrid_search":        {"query", "limit", "tags"},
	"import_memories_tool": {"data", "dedup_threshold"},
	"list_recent":          {"limit", "source", "tags"},
	"query_join":           {"start_entity", "predicate_path", "hop_limit", "direction", "profile"},
	"store_memory":         {"content", "tags", "source"},
	"store_triple":         {"subject", "predicate", "object_", "profile", "source_memory_id", "metadata"},
}
