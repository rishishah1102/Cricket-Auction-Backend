package middleware

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

// Recover turns a panic into a logged 500 envelope.
func Recover(l *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			l.Error("panic recovered",
				zap.String("requestId", c.GetString("requestId")),
				zap.Any("panic", v),
				zap.Stack("stack"),
			)
			respond.Error(c, apperr.Internal(fmt.Errorf("panic: %v", v)))
		}()
		c.Next()
	}
}
