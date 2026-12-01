package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Prune removes expired history in batches without changing operator rule configuration.
func (s Store) Prune(ctx context.Context) error {
	return s.Pool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, query := range []string{
			`DELETE FROM alert_rules WHERE (organization_id,id) IN (
 SELECT r.organization_id,r.id FROM alert_rules r JOIN incident_checks ch ON ch.organization_id=r.organization_id AND ch.check_id=r.check_id
 WHERE ch.deleted AND ch.changed_at<now()-interval '400 days' LIMIT 10000)`,
			`DELETE FROM incident_checks WHERE (organization_id,check_id) IN (
 SELECT ch.organization_id,ch.check_id FROM incident_checks ch WHERE ch.deleted AND ch.changed_at<now()-interval '400 days'
 AND NOT EXISTS(SELECT FROM alert_rules r WHERE r.organization_id=ch.organization_id AND r.check_id=ch.check_id) LIMIT 10000)`,
			`DELETE FROM incident_resources WHERE (organization_id,resource_id) IN (
 SELECT organization_id,resource_id FROM incident_resources WHERE NOT active AND changed_at<now()-interval '400 days' LIMIT 10000)`,
			`DELETE FROM incident_outbox WHERE id IN (SELECT id FROM incident_outbox WHERE sent_at<now()-interval '7 days' LIMIT 10000)`,
			`DELETE FROM incident_timeline WHERE (organization_id,incident_id,revision) IN (
 SELECT organization_id,incident_id,revision FROM incident_timeline WHERE changed_at<now()-interval '400 days' LIMIT 10000)`,
			`DELETE FROM alert_rules WHERE enabled AND (organization_id,id) IN (
 SELECT c.organization_id,c.rule_id FROM incident_cursors c JOIN alert_rules r ON r.organization_id=c.organization_id AND r.id=c.rule_id
 WHERE r.enabled AND c.state IN ('','resolved') AND c.observed_at<now()-interval '400 days' LIMIT 10000)`,
		} {
			if _, err := tx.Exec(ctx, query); err != nil {
				return err
			}
		}
		return nil
	})
}
