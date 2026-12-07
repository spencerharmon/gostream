package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"gostream/internal/gostorm/torr"
)

// clientDebug serves the BitTorrent client's connection statistics (JSON) or, with ?status=1,
// its full text status - read-only diagnostics for peer connectivity.
func clientDebug(c *gin.Context) {
	if c.Query("status") == "1" {
		c.Status(http.StatusOK)
		c.Header("Content-Type", "text/plain; charset=utf-8")
		if !torr.WriteClientStatus(c.Writer) {
			c.String(http.StatusServiceUnavailable, "client not running")
		}
		return
	}
	stats, ok := torr.ClientStats()
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "client not running"})
		return
	}
	c.JSON(http.StatusOK, stats)
}
