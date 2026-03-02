package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"

	"golang.org/x/oauth2/google"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
)

// Config holds all runtime configuration read from environment variables.
type Config struct {
	// Google Drive
	CredentialsFile string // path to service-account JSON key file
	FolderID        string // Google Drive folder ID to watch

	// State
	StateFile string // JSON file that persists the last-seen timestamp

	// Bamboo
	BambooBaseURL string // e.g. https://bamboo.example.com
	BambooPlanKey string // e.g. PROJ-PLAN
	BambooToken   string // personal-access token or basic-auth "<user>:<pass>"
}

// State is persisted between runs so we only react to truly new files.
type State struct {
	LastChecked time.Time `json:"last_checked"`
}

func loadConfig() Config {
	cfg := Config{
		CredentialsFile: getEnv("GDRIVE_CREDENTIALS_FILE", "credentials.json"),
		FolderID:        mustEnv("GDRIVE_FOLDER_ID"),
		StateFile:       getEnv("STATE_FILE", "state.json"),
		BambooBaseURL:   mustEnv("BAMBOO_BASE_URL"),
		BambooPlanKey:   mustEnv("BAMBOO_PLAN_KEY"),
		BambooToken:     mustEnv("BAMBOO_TOKEN"),
	}
	return cfg
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("required environment variable %q is not set", key)
	}
	return v
}

// loadState reads the persisted state; returns a zero-value State when the
// file does not exist yet (first run).
func loadState(path string) State {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return State{}
		}
		log.Fatalf("reading state file %q: %v", path, err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		log.Fatalf("parsing state file %q: %v", path, err)
	}
	return s
}

// saveState writes the state to disk atomically.
func saveState(path string, s State) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		log.Fatalf("marshalling state: %v", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		log.Fatalf("writing temp state file: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Fatalf("renaming state file: %v", err)
	}
}

// newDriveService creates an authenticated Google Drive client using a
// service-account key file.
func newDriveService(ctx context.Context, credentialsFile string) *drive.Service {
	data, err := os.ReadFile(credentialsFile)
	if err != nil {
		log.Fatalf("reading credentials file %q: %v", credentialsFile, err)
	}
	creds, err := google.CredentialsFromJSON(ctx, data, drive.DriveReadonlyScope)
	if err != nil {
		log.Fatalf("creating credentials from JSON: %v", err)
	}
	svc, err := drive.NewService(ctx, option.WithCredentials(creds))
	if err != nil {
		log.Fatalf("creating Drive service: %v", err)
	}
	return svc
}

// listNewFiles returns files inside folderID that were created after sinceTime.
// An empty sinceTime means "return everything".
func listNewFiles(ctx context.Context, svc *drive.Service, folderID string, sinceTime time.Time) ([]*drive.File, error) {
	q := fmt.Sprintf("'%s' in parents and trashed = false", folderID)
	if !sinceTime.IsZero() {
		// RFC 3339 is the format the Drive API expects.
		q += fmt.Sprintf(" and createdTime > '%s'", sinceTime.UTC().Format(time.RFC3339))
	}

	var files []*drive.File
	pageToken := ""
	for {
		call := svc.Files.List().
			Q(q).
			Fields("nextPageToken, files(id, name, createdTime, mimeType)").
			OrderBy("createdTime desc").
			Context(ctx)
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}
		result, err := call.Do()
		if err != nil {
			return nil, fmt.Errorf("Drive API list: %w", err)
		}
		files = append(files, result.Files...)
		if result.NextPageToken == "" {
			break
		}
		pageToken = result.NextPageToken
	}
	return files, nil
}

// triggerBambooBuild queues a new build for the given plan via the Bamboo
// REST API.  bambooToken should be a Bearer token (personal-access token) or
// a "user:password" string for HTTP Basic auth.
func triggerBambooBuild(baseURL, planKey, bambooToken string) error {
	endpoint := fmt.Sprintf("%s/rest/api/latest/queue/%s", baseURL, url.PathEscape(planKey))

	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	// Support both Bearer tokens and Basic auth ("user:password").
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bambooToken)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Bamboo returned HTTP %d for plan %s", resp.StatusCode, planKey)
	}
	return nil
}

func main() {
	cfg := loadConfig()
	state := loadState(cfg.StateFile)

	checkTime := time.Now().UTC()
	log.Printf("checking Google Drive folder %s for files created after %s",
		cfg.FolderID, state.LastChecked)

	ctx := context.Background()
	svc := newDriveService(ctx, cfg.CredentialsFile)

	newFiles, err := listNewFiles(ctx, svc, cfg.FolderID, state.LastChecked)
	if err != nil {
		log.Fatalf("listing new files: %v", err)
	}

	if len(newFiles) == 0 {
		log.Println("no new files found — skipping Bamboo trigger")
		saveState(cfg.StateFile, State{LastChecked: checkTime})
		return
	}

	log.Printf("found %d new file(s):", len(newFiles))
	for _, f := range newFiles {
		log.Printf("  • %s (id=%s, created=%s)", f.Name, f.Id, f.CreatedTime)
	}

	log.Printf("triggering Bamboo build for plan %s ...", cfg.BambooPlanKey)
	if err := triggerBambooBuild(cfg.BambooBaseURL, cfg.BambooPlanKey, cfg.BambooToken); err != nil {
		log.Fatalf("triggering Bamboo build: %v", err)
	}
	log.Println("Bamboo build queued successfully")

	saveState(cfg.StateFile, State{LastChecked: checkTime})
}
