package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func PreviewTaskSettlement(c *gin.Context) { runTaskSettlement(c, "") }
func ApplyTaskSettlement(c *gin.Context) {
	var body struct{ Digest string }
	if c.ShouldBindJSON(&body) != nil || len(body.Digest) != 64 {
		common.ApiErrorMsg(c, "请先重新核算")
		return
	}
	runTaskSettlement(c, body.Digest)
}
func runTaskSettlement(c *gin.Context, digest string) {
	summary, err := model.SettleHistoricalTasks(c.Request.Context(), c.GetInt("id"), digest)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, summary)
}
