package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"xraykeeper/internal/model"
	"xraykeeper/internal/xraycfg"
)

// isOwner reports whether owner.
func (b *bot) isOwner(userID int64) bool {
	if b.cfg.ownerUserID <= 0 {
		return false
	}
	return userID == b.cfg.ownerUserID
}

// buildUserLink resolves a username or email to a user and renders its VLESS+REALITY connection link.
func (b *bot) buildUserLink(ctx context.Context, query string) (string, error) {
	query = strings.TrimSpace(query)
	query = strings.TrimPrefix(query, "@")
	if query == "" {
		return "", errors.New("username or email is required")
	}
	if strings.TrimSpace(b.cfg.linkAddress) == "" || strings.TrimSpace(b.cfg.linkServerName) == "" || strings.TrimSpace(b.cfg.linkPublicKey) == "" || strings.TrimSpace(b.cfg.linkShortID) == "" {
		return "", errors.New("link settings are incomplete on server; run `xraykeeper deploy <server>` and retry")
	}

	policies, err := b.fetchQuotaPolicies(ctx)
	if err != nil {
		return "", err
	}
	if len(policies) == 0 {
		return "", errors.New("no users are available on server")
	}

	pol, username, err := findPolicyForQuery(query, policies)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pol.UUID) == "" {
		return "", fmt.Errorf("user %s has empty UUID in quota policy", username)
	}

	link := xraycfg.BuildVLESSLink(xraycfg.LinkInput{
		Address:    b.cfg.linkAddress,
		Port:       443,
		UUID:       pol.UUID,
		ServerName: b.cfg.linkServerName,
		Password:   b.cfg.linkPublicKey,
		ShortID:    strings.TrimSpace(b.cfg.linkShortID),
		Label:      "xraykeeper-" + username,
	})
	return link, nil
}

func (b *bot) sendUserLinkWithQRCode(ctx context.Context, chatID int64, link string, replyMarkup any) error {
	png, err := renderUserLinkQRCodePNG(link)
	if err != nil {
		return fmt.Errorf("render user link QR: %w", err)
	}
	if err := b.sendPlainMessage(ctx, chatID, link, nil); err != nil {
		return err
	}
	return b.sendPhoto(ctx, chatID, "xraykeeper-user-link.png", bytes.NewReader(png), "User link QR", replyMarkup)
}

// findPolicyForQuery matches query against the policies by email or username and returns the resolved policy and username.
func findPolicyForQuery(query string, policies []model.QuotaUserPolicy) (model.QuotaUserPolicy, string, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	query = strings.TrimPrefix(query, "@")
	if query == "" {
		return model.QuotaUserPolicy{}, "", errors.New("username or email is required")
	}

	if strings.Contains(query, "@") {
		for _, p := range policies {
			if strings.EqualFold(strings.TrimSpace(p.Email), query) {
				return p, usernameFromEmail(p.Email), nil
			}
		}
		return model.QuotaUserPolicy{}, "", fmt.Errorf("user %q not found", query)
	}

	var matches []model.QuotaUserPolicy
	for _, p := range policies {
		if strings.EqualFold(usernameFromEmail(p.Email), query) {
			matches = append(matches, p)
		}
	}
	if len(matches) == 0 {
		return model.QuotaUserPolicy{}, "", fmt.Errorf("username %q not found", query)
	}
	if len(matches) > 1 {
		return model.QuotaUserPolicy{}, "", fmt.Errorf("multiple users found for %q, send full email", query)
	}
	return matches[0], usernameFromEmail(matches[0].Email), nil
}

// usernameFromEmail returns the local part of an email (the text before '@').
func usernameFromEmail(email string) string {
	email = strings.TrimSpace(email)
	if i := strings.Index(email, "@"); i > 0 {
		return email[:i]
	}
	return email
}
