package browser

import "errors"

const (
	ExtensionID   = "ajaccdflanpgmplaajclagipabihdhcf"
	AllowedOrigin = chromeExtensionScheme + ExtensionID + "/"

	// StoreExtensionID must only be set in source after review of the
	// Chrome Web Store draft ID. Empty disables the Store origin.
	StoreExtensionID = "kbefeccjdoigfffocalbjhfeenpgdonf"

	chromeExtensionScheme = "chrome-extension://"
)

var ErrUnexpectedOrigin = errors.New("unexpected chrome extension origin")

type OriginKind uint8

const (
	OriginDenied OriginKind = iota
	OriginUnpacked
	OriginStore
)

// ClassifyOrigin accepts only exact canonical entries in the compiled allowlist.
func ClassifyOrigin(origin string) OriginKind {
	return classifyOrigin(origin, StoreExtensionID)
}

func classifyOrigin(origin, storeID string) OriginKind {
	if origin == AllowedOrigin {
		return OriginUnpacked
	}
	if store := storeOrigin(storeID); store != "" && origin == store {
		return OriginStore
	}
	return OriginDenied
}

func allowedOrigins(storeID string) []string {
	origins := []string{AllowedOrigin}
	if store := storeOrigin(storeID); store != "" {
		origins = append(origins, store)
	}
	return origins
}

func storeOrigin(storeID string) string {
	if len(storeID) != 32 || storeID == ExtensionID {
		return ""
	}
	for i := 0; i < len(storeID); i++ {
		if storeID[i] < 'a' || storeID[i] > 'p' {
			return ""
		}
	}
	return chromeExtensionScheme + storeID + "/"
}
