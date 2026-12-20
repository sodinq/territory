package paper

import (
	"context"
	"fmt"

	"github.com/sodinq/territory/internal/java"
)

func NewJavaLocator() JavaLocator {
	return &javaLocator{}
}

type javaLocator struct{}

func (l *javaLocator) Locate(ctx context.Context, major string) (string, bool, error) {
	path, found, err := java.NewLocator().Locate(ctx, major)
	if err != nil {
		return "", false, fmt.Errorf("paper: locate java: %w", err)
	}
	return path, found, nil
}
