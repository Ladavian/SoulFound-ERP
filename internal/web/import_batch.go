package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
)

// 只对追加库存流水的整批明细去重。先占位，避免并发提交和中途断线重复写入。
func importBatch[T any](r *http.Request, svc *service.Service, kind string, rows []T, run func(context.Context, []T, *model.User) (service.ImportResult, error)) (service.ImportResult, error) {
	ctx := r.Context()
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, v := range []any{kind, strings.TrimSpace(r.PostFormValue("batch")), rows} {
		if err := enc.Encode(v); err != nil {
			return service.ImportResult{}, err
		}
	}
	key := fmt.Sprintf("%x", h.Sum(nil))
	db := svc.Store.DB()
	result, err := db.ExecContext(ctx, "INSERT INTO stock_import_batches(fingerprint,state) VALUES(?, 'running') ON CONFLICT(fingerprint) DO NOTHING", key)
	if err != nil {
		return service.ImportResult{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return service.ImportResult{}, err
	}
	if n == 0 {
		var state, at string
		if err := db.QueryRowContext(ctx, "SELECT state,started_at FROM stock_import_batches WHERE fingerprint=?", key).Scan(&state, &at); err != nil {
			return service.ImportResult{}, err
		}
		status := map[string]string{"running": "正在处理或上次中断，请先核对库存流水", "done": "已完成", "partial": "上次有异常，请只补传未成功的记录"}[state]
		msg := fmt.Sprintf("已阻止重复导入。相同批次于 %s UTC 开始导入，%s。本次没有写入库存。", at, status)
		return service.ImportResult{Total: len(rows), Skipped: len(rows), Errors: []string{msg}}, nil
	}
	res, runErr := run(ctx, rows, userFrom(r))
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	state := "done"
	if runErr != nil || len(res.Errors) > 0 {
		state = "partial"
	}
	if res.Created == 0 && res.Updated == 0 && runErr == nil {
		_, err = db.ExecContext(finish, "DELETE FROM stock_import_batches WHERE fingerprint=?", key)
	} else {
		_, err = db.ExecContext(finish, "UPDATE stock_import_batches SET state=? WHERE fingerprint=?", state, key)
	}
	if runErr != nil {
		return res, runErr
	}
	if err != nil {
		res.Errors = append(res.Errors, "批次状态保存失败，请先核对流水，勿重复上传。")
	}
	return res, nil
}
