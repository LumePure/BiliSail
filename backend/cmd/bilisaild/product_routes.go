package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/CKopoer/BiliSail/backend/extensionbridge"
	"github.com/CKopoer/BiliSail/backend/internal/ai"
	"github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func registerProductRoutes(
	ctx context.Context,
	mux *http.ServeMux,
	store *sqlite.Store,
	authenticator sourceapi.Authenticator,
	principal sourceapi.Principal,
	now time.Time,
	extensionOptions *extensionbridge.Options,
) error {
	if mux == nil || store == nil || authenticator == nil {
		return errors.New("product routes require a mux, store and authenticator")
	}
	if principal.AllowsSource(bilibili.SourceID) {
		if _, err := store.UpsertCapabilities(
			context.Background(),
			principal.ID,
			bilibili.SourceID,
			bilibili.Capabilities(),
			now.UnixMilli(),
		); err != nil {
			return err
		}
	}

	service := recommendation.New(store, store, recommendation.Options{Background: store})
	for pattern, handler := range recommendationapi.Routes(service, authenticator) {
		mux.Handle(pattern, handler)
	}
	aiService := ai.NewService(store, service, time.Now)
	for pattern, handler := range aiService.AIHandlers(authenticator) {
		mux.Handle(pattern, handler)
	}
	if err := registerLegacyExtensionBridge(mux, extensionOptions); err != nil {
		return err
	}
	go service.RunBackground(ctx, principal)
	return nil
}

func registerLegacyExtensionBridge(mux *http.ServeMux, options *extensionbridge.Options) error {
	if options == nil {
		return nil
	}
	if err := extensionbridge.RegisterRoutes(mux, *options); err != nil {
		return err
	}
	options.Pairing.Register(mux)
	return nil
}
