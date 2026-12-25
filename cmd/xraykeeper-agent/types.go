package main

import (
	"context"

	"xraykeeper/internal/model"
)

type runtimeReq struct {
	InboundTag string `json:"inbound_tag"`
	Email      string `json:"email"`
	UUID       string `json:"uuid"`
}

type quotaSyncReq struct {
	Users []model.QuotaUserPolicy `json:"users"`
}

type usersSyncReq struct {
	Users []model.UserPolicy `json:"users"`
}

type quotaResetReq struct {
	Email string `json:"email"`
}

type debugStartReq struct {
	Email    string `json:"email"`
	Duration string `json:"duration"`
}

type debugStopReq struct {
	Email string `json:"email"`
}

const telegramNotifyEndpoint = "http://xraykeeper-telegram-bot:8080/notify"

type quotaPolicyLister interface {
	ListQuotaPolicies(ctx context.Context) ([]model.QuotaUserPolicy, error)
}
