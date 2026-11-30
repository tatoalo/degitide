package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
)

type MCPClient struct {
	Name        string `json:"client_name,omitempty"`
	RedirectURI string `json:"redirect_uri"`
	SecretHash  string `json:"secret_sha256"`
}

type MCPConfig struct {
	Origin  string               `json:"origin"`
	Clients map[string]MCPClient `json:"clients"`
}

func LoadMCPConfig(path string) (*MCPConfig, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg MCPConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, errors.New("invalid MCP configuration JSON")
	}
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || cfg.Origin != "https://"+origin.Host {
		return nil, errors.New("MCP origin must be a dedicated HTTPS origin without a trailing slash")
	}
	if len(cfg.Clients) == 0 {
		return nil, errors.New("register at least one MCP client")
	}
	for id, client := range cfg.Clients {
		callback, err := url.Parse(client.RedirectURI)
		if id == "" || strings.ContainsAny(id, "\r\n\t :") || err != nil || callback.Scheme != "https" || callback.Hostname() == "" || callback.User != nil || strings.Contains(client.RedirectURI, "#") {
			return nil, errors.New("each MCP client needs an ID and an exact HTTPS redirect URI")
		}
		hash, err := hex.DecodeString(client.SecretHash)
		if err != nil || len(hash) != sha256.Size {
			return nil, errors.New("each MCP client needs a SHA-256 secret digest")
		}
		client.SecretHash = hex.EncodeToString(hash)
		cfg.Clients[id] = client
	}
	return &cfg, nil
}
