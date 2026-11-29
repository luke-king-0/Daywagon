package httpapi

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/aws/smithy-go"
)

// logErrorKind logs the error kind only: SDK and pricing errors can echo addresses, place IDs or coordinates.
func logErrorKind(msg string, err error) {
	kind := fmt.Sprintf("%T", err)
	var ae smithy.APIError
	if errors.As(err, &ae) {
		kind = ae.ErrorCode()
	}
	slog.Error(msg, "kind", kind)
}
