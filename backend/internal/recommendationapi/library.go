package recommendationapi

import (
	"net/http"

	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func mountLibrary(route func(string, int, action), s Service) {
	const collectionPath = accountPath + "/recommendation-library/{collection}"
	const itemPath = collectionPath + "/{candidate}"
	route("GET "+collectionPath, 200, func(_ http.ResponseWriter, r request) (any, error) {
		query := r.URL.Query()
		count, err := limit(query.Get("limit"))
		if err != nil {
			return nil, err
		}
		collection := r.PathValue("collection")
		before := query.Get("before")
		switch collection {
		case "opened", "shown", "dismissed":
			items, next, err := s.LibraryHistory(r.Context(), r.p, r.scope, collection, before, count)
			return resultPage[rec.HistoryItem]{Items: items, Next: next}, err
		default:
			items, next, err := s.SavedItems(r.Context(), r.p, r.scope, collection, before, count)
			return resultPage[rec.SavedItem]{Items: items, Next: next}, err
		}
	})
	change := func(r request, operation rec.SavedChange) (any, error) {
		return s.ChangeSaved(r.Context(), r.p, r.scope, r.PathValue("collection"), r.PathValue("candidate"), operation)
	}
	route("PUT "+itemPath, 200, func(_ http.ResponseWriter, r request) (any, error) {
		return change(r, rec.SavedChange{Action: "save"})
	})
	route("DELETE "+itemPath, 200, func(_ http.ResponseWriter, r request) (any, error) {
		return change(r, rec.SavedChange{Action: "remove"})
	})
	route("PATCH "+itemPath, 200, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			NativeAction string `json:"nativeAction"`
			NativeStatus string `json:"nativeStatus"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		if input.NativeAction != "add" && input.NativeAction != "remove" {
			return nil, sourceapi.Error(400, "invalid_native_action", "unknown native operation")
		}
		switch input.NativeStatus {
		case "succeeded", "failed", "unknown":
			return change(r, rec.SavedChange{
				Action: "native", NativeAction: input.NativeAction, NativeStatus: input.NativeStatus,
			})
		default:
			return nil, sourceapi.Error(400, "invalid_native_status", "unknown native operation outcome")
		}
	})
}
