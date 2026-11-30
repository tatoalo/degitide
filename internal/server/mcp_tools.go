package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tatoalo/degitide/internal/db"
	"gorm.io/gorm"
)

type mcpAccount struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	LastPull string `json:"last_pull"`
}

type accountInput struct {
	AccountID string `json:"account_id" jsonschema:"An account ID from list_accounts"`
}

func grantedAccounts(req *mcp.CallToolRequest) []string {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil
	}
	ids, _ := req.Extra.TokenInfo.Extra["accounts"].([]string)
	return ids
}

func (s *Server) mcpTools() http.Handler {
	api := mcp.NewServer(&mcp.Implementation{Name: "degitide", Version: s.options.Version}, nil)
	closed := false
	tool := func(name, description string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed}}
	}
	mcp.AddTool(api, tool("list_accounts", "List the accounts shared with this connection and their last successful sync."), func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		accounts := []mcpAccount{}
		err := s.db.WithContext(ctx).Model(&db.Account{}).Select("id, name, last_pull").Where("id IN ?", grantedAccounts(req)).Order("id").Scan(&accounts).Error
		if err != nil {
			return nil, nil, errors.New("saved accounts unavailable")
		}
		return nil, map[string]any{"accounts": accounts}, nil
	})
	addAccountTool := func(name, description string, read func(*db.DB, string) (any, error)) {
		mcp.AddTool(api, tool(name, description), func(ctx context.Context, req *mcp.CallToolRequest, in accountInput) (*mcp.CallToolResult, any, error) {
			if !slices.Contains(grantedAccounts(req), in.AccountID) {
				return nil, nil, errors.New("account unavailable to this connection")
			}
			result, err := read(&db.DB{DB: s.db.WithContext(ctx)}, in.AccountID)
			if err != nil {
				return nil, nil, errors.New("saved portfolio data unavailable")
			}
			return nil, result, nil
		})
	}
	addAccountTool("get_portfolio_snapshot", "Read holdings and broker valuation from one saved snapshot, with sync and valuation timestamps.", mcpSnapshot)
	addAccountTool("list_transactions", "Read the 100 most recent saved transactions, newest first.", func(data *db.DB, id string) (any, error) {
		rows := []db.Transaction{}
		err := data.Where("account_id = ?", id).Omit("RawJSON").Order("date DESC, id ASC").Limit(100).Find(&rows).Error
		return map[string]any{"transactions": rows}, err
	})
	addAccountTool("get_value_history", "Read saved securities values by date and currency. Changes in value include purchases and sales.", func(data *db.DB, id string) (any, error) {
		points, err := data.ValueHistory(id)
		return map[string]any{"history": points}, err
	})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return api }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func mcpSnapshot(data *db.DB, id string) (any, error) {
	var result struct {
		AccountID    string              `json:"account_id"`
		LastPull     string              `json:"last_pull"`
		SnapshotDate *time.Time          `json:"snapshot_date"`
		Holdings     []db.Holding        `json:"holdings"`
		Valuation    *db.BrokerValuation `json:"valuation"`
	}
	err := data.Transaction(func(tx *gorm.DB) error {
		data := &db.DB{DB: tx}
		var account db.Account
		if err := data.Where("id = ?", id).First(&account).Error; err != nil {
			return err
		}
		result.AccountID, result.LastPull = id, account.LastPull
		var err error
		result.Holdings, result.SnapshotDate, err = data.CurrentHoldings(account)
		if err != nil {
			return err
		}
		result.Valuation, err = data.GetBrokerValuation(id)
		return err
	})
	return result, err
}
