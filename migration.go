package gindog

// Migration is a single pairing of an up.sql and down.sql file under
// the migrations directory. SQL bodies are loaded lazily by the
// collector; the paths are retained for diagnostic messages.
type Migration struct {
	Version  string
	Name     string
	UpSQL    string
	DownSQL  string
	UpPath   string
	DownPath string
}
