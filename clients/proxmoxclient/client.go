// Package proxmoxclient provides a simple client for interacting with a Proxmox VE server via its HTTP API.
//
// Example usage:
//
//	client, err := proxmoxclient.New("https://proxmox.example.com")
//	if err != nil {
//		log.Fatal(err)
//	}
//	version, err := client.Version()
//	vms, err := client.ListComputeResources(ctx)
//	backups, err := client.ListBackups(ctx, "pve2", "pbs")
package proxmoxclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Option is a function that configures a Client
type Option func(*Client)

// Client represents a Proxmox VE API client.
// Use New() to create a new client for a given Proxmox host.
type Client struct {
	baseURL *url.URL
	token   string
	logger  *slog.Logger
}

// New and Options

// WithToken sets the API token for authentication
func WithToken(token string) Option {
	return func(c *Client) {
		c.token = token
	}
}

// WithLogger sets the logger for the client
func WithLogger(logger *slog.Logger) Option {
	return func(c *Client) {
		c.logger = logger
	}
}

// New creates a new Client for the given Proxmox VE host.
// The host should include the scheme (e.g., "https://proxmox.example.com").
// Options can be provided to configure the client.
func New(host string, opts ...Option) (*Client, error) {
	baseURL, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("invalid host URL: %w", err)
	}

	client := &Client{
		baseURL: baseURL,
		logger:  slog.Default(),
	}

	for _, opt := range opts {
		opt(client)
	}

	return client, nil
}

// Host returns the host part of the URL the client is using.
// This returns just the hostname (e.g., "pve2" from "https://pve2.d.ne4.org").
func (c *Client) Host() string {
	hostname := c.baseURL.Hostname()
	// Extract just the first part before the first dot
	if dotIndex := strings.Index(hostname, "."); dotIndex != -1 {
		return hostname[:dotIndex]
	}
	return hostname
}

// Exported Methods

// Version retrieves the Proxmox VE version information by calling the /api2/json/version endpoint.
// It returns the raw response body as a string, or an error if the request fails.
func (c *Client) Version() (string, error) {
	resp, err := c.doRequest(context.Background(), http.MethodGet, "/api2/json/version")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// ListComputeResources retrieves all resources (VMs and LXCs) across the entire Proxmox cluster.
// It queries the /api2/json/cluster/resources endpoint to get cluster-wide resource information.
func (c *Client) ListComputeResources(ctx context.Context) ([]Resource, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, "/api2/json/cluster/resources?type=vm")
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var response struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	resources := make([]Resource, 0, len(response.Data))
	for _, rawResource := range response.Data {
		var resource Resource
		if err := json.Unmarshal(rawResource, &resource); err != nil {
			// Skip invalid entries rather than failing completely
			continue
		}
		resources = append(resources, resource)
	}

	return resources, nil
}

// ListBackups retrieves all backups from a specific storage on a specific node.
// It queries the /api2/json/nodes/{node}/storage/{storage}/content endpoint with content=backup filter.
// The node parameter specifies which Proxmox node to query (e.g., "pve2").
// The storage parameter specifies which storage to query (e.g., "pbs").
func (c *Client) ListBackups(ctx context.Context, node, storage string) ([]Backup, error) {
	path := fmt.Sprintf("/api2/json/nodes/%s/storage/%s/content?content=backup", node, storage)

	resp, err := c.doRequest(ctx, http.MethodGet, path)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var response struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	backups := make([]Backup, 0, len(response.Data))
	for _, rawBackup := range response.Data {
		var backup Backup
		if err := json.Unmarshal(rawBackup, &backup); err != nil {
			// Skip invalid entries rather than failing completely
			c.logger.Warn("Failed to unmarshal backup entry", "error", err, "data", string(rawBackup))
			continue
		}
		backups = append(backups, backup)
	}

	return backups, nil
}

// Backup creates a backup of a virtual machine and returns the task ID.
// It calls the /api2/json/nodes/{node}/vzdump endpoint to initiate the backup process.
// The VMID parameter specifies which VM to backup.
// The storage parameter specifies the storage target for the backup.
// The node parameter specifies which Proxmox node to use for the backup.
// Optional parameters can be provided using BackupOption functions.
func (c *Client) Backup(ctx context.Context, node string, vmid VMID, storage string, opts ...BackupOption) (TaskID, error) {
	path := fmt.Sprintf("/api2/json/nodes/%s/vzdump", node)

	// Initialize backup parameters with defaults
	params := &backupParams{}

	// Apply any provided options
	for _, opt := range opts {
		opt(params)
	}

	// Build query parameters from params map
	queryParams := url.Values{}
	for k, v := range params.params {
		queryParams.Set(k, v)
	}
	// Always set/override vmid and storage from arguments
	queryParams.Set("vmid", fmt.Sprintf("%d", vmid))
	queryParams.Set("storage", storage)

	// Add parameters to path
	if len(queryParams) > 0 {
		path += "?" + queryParams.Encode()
	}

	resp, err := c.doRequest(ctx, http.MethodPost, path)
	if err != nil {
		return "", fmt.Errorf("failed to execute backup request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response body: %w", err)
	}

	// Log the response
	c.logger.Info("Proxmox backup response",
		"vmid", vmid,
		"storage", storage,
		"node", node,
		"params", params.params,
		"response", string(body))

	var response backupTaskResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return "", fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return TaskID(response.Data), nil
}

// TaskStatus retrieves the status of a task by its UPID (TaskID) on a given node.
// It calls /api2/json/nodes/{node}/tasks/{upid}/status
func (c *Client) TaskStatus(ctx context.Context, node string, taskID TaskID) (*TaskStatus, error) {
	path := fmt.Sprintf("/api2/json/nodes/%s/tasks/%s/status", node, string(taskID))

	resp, err := c.doRequest(ctx, http.MethodGet, path)
	if err != nil {
		return nil, fmt.Errorf("failed to execute task status request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var response struct {
		Data TaskStatus `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return &response.Data, nil
}

// sysAuditPrivilege is the privilege Proxmox requires to list other users' tasks.
const sysAuditPrivilege = "Sys.Audit"

// stateChangeTaskTypes are the task log types after which a stopped guest's
// disks may differ from an earlier backup.
var stateChangeTaskTypes = map[string]bool{
	"qmstart":    true,
	"qmstop":     true,
	"qmshutdown": true,
	"qmreboot":   true,
	"qmreset":    true,
	"qmrestore":  true,
	"qmrollback": true,
	"vzstart":    true,
	"vzstop":     true,
	"vzshutdown": true,
	"vzreboot":   true,
	"vzrestore":  true,
	"vzrollback": true,
}

// LastStateChange returns the time of the most recent task in the node's log
// that started, stopped, restored or rolled back the guest. Failed tasks count,
// since they may have had an effect. found is false when there is no such task.
//
// The log only reaches back a limited time, because Proxmox rotates it by size,
// and it has no record of a guest shut down from within. Without Sys.Audit on
// the node Proxmox silently omits other users' tasks, so check CanAuditTasks
// before relying on found being false.
// It queries GET /api2/json/nodes/{node}/tasks filtered to the given vmid.
func (c *Client) LastStateChange(ctx context.Context, node string, vmid VMID) (time.Time, bool, error) {
	path := fmt.Sprintf("/api2/json/nodes/%s/tasks?vmid=%d&source=archive&limit=500", node, vmid)

	var response struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := c.getJSON(ctx, path, &response); err != nil {
		return time.Time{}, false, err
	}

	var (
		latest time.Time
		found  bool
	)
	for _, rawTask := range response.Data {
		var task Task
		if err := json.Unmarshal(rawTask, &task); err != nil {
			// Skip invalid entries rather than failing completely.
			c.logger.Warn("Failed to unmarshal task entry", "error", err, "data", string(rawTask))
			continue
		}
		if !stateChangeTaskTypes[task.Type] {
			continue
		}
		changed := task.EndTime
		if changed.IsZero() {
			changed = task.StartTime
		}
		if !found || changed.After(latest) {
			latest = changed
			found = true
		}
	}

	return latest, found, nil
}

// CanAuditTasks reports whether the API token may see every user's tasks on the
// node, rather than only its own.
// It queries GET /api2/json/access/permissions for the node's path.
func (c *Client) CanAuditTasks(ctx context.Context, node string) (bool, error) {
	aclPath := "/nodes/" + node

	var response struct {
		Data map[string]map[string]int `json:"data"`
	}
	if err := c.getJSON(ctx, "/api2/json/access/permissions?path="+aclPath, &response); err != nil {
		return false, err
	}

	// The value is the propagate flag; the key's presence is the grant.
	_, ok := response.Data[aclPath][sysAuditPrivilege]
	return ok, nil
}

// Non-exported Methods

// getJSON performs a GET request and decodes the JSON response body into out.
func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	resp, err := c.doRequest(ctx, http.MethodGet, path)
	if err != nil {
		return fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("failed to unmarshal response: %w", err)
	}
	return nil
}

// buildURL constructs a proper URL by joining the base host with the given path.
// It handles cases where the host may or may not have a trailing slash.
func (c *Client) buildURL(path string) (string, error) {
	pathURL, err := url.Parse(path)
	if err != nil {
		return "", fmt.Errorf("invalid path: %w", err)
	}

	resolvedURL := c.baseURL.ResolveReference(pathURL)
	return resolvedURL.String(), nil
}

// doRequest performs an HTTP request with the configured authentication
func (c *Client) doRequest(ctx context.Context, method, path string) (*http.Response, error) {
	url, err := c.buildURL(path)
	if err != nil {
		return nil, fmt.Errorf("failed to build URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if c.token != "" {
		req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s", c.token))
	}

	// Log the request details
	c.logger.Info("Proxmox API request",
		"method", method,
		"url", url)

	return http.DefaultClient.Do(req)
}

// maxErrorBodyBytes caps how much of an error response body is kept in an
// error message, so a stray HTML page can't flood the logs.
const maxErrorBodyBytes = 512

// statusError builds an error for a non-200 response. Proxmox reports the
// underlying failure in the HTTP reason phrase (e.g. "500 storage 'pbs' is not
// online") and sometimes in the body, so both are included: without them a
// bare status code gives no clue whether the problem is the request, the
// credentials, or the storage backend.
func statusError(resp *http.Response) error {
	msg := strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprintf("%d", resp.StatusCode)))

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err == nil {
		if detail := strings.TrimSpace(string(body)); detail != "" && detail != `{"data":null}` {
			if msg != "" {
				msg += ": "
			}
			msg += detail
		}
	}

	if msg == "" {
		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}
	return fmt.Errorf("unexpected status code: %d (%s)", resp.StatusCode, msg)
}
