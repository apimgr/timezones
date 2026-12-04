package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/server"
)

func processUpdateRollbackNotice(ctx context.Context, dataDir string, cfg *config.Config, store *database.Store) {
	notice, path, err := readUpdateRollbackNotice(dataDir)
	if err != nil {
		log.Printf("WARN: cannot read update rollback notice: %v", err)
		return
	}
	if notice == nil {
		return
	}
	details, err := json.Marshal(map[string]string{
		"previous_version": notice.PreviousVersion,
		"attempted_version": notice.AttemptedVersion,
		"failure_stage": notice.FailureStage,
		"reason": notice.Reason,
	})
	if err != nil {
		log.Printf("WARN: cannot encode update rollback audit details: %v", err)
		return
	}
	driver, _ := cfg.Server.Database["driver"].(string)
	auditTable := database.TableName(driver, "audit_log")
	for _, action := range []string{"update.rollback_started", "update.rolled_back"} {
		err = store.Write(ctx, func(tx *sql.Tx) error {
			_, writeErr := tx.ExecContext(ctx, "INSERT INTO "+auditTable+"(level,category,action,details,success) VALUES(?,?,?,?,0)", "warning", "system", action, string(details))
			return writeErr
		})
		if err != nil {
			log.Printf("WARN: cannot record %s audit event: %v", action, err)
			return
		}
	}
	if err := server.SendUpdateFailedNotice(ctx, cfg, notice.PreviousVersion, notice.AttemptedVersion, notice.FailureStage, notice.Reason); err != nil {
		log.Printf("WARN: cannot send update failure notification: %v", err)
		return
	}
	if err := completeUpdateRollbackNotice(path); err != nil {
		log.Printf("WARN: cannot complete update rollback notification handoff: %v", err)
	}
}
