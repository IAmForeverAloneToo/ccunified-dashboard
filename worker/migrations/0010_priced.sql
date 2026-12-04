-- Upload format 3: the token counts weighted by the vendors' surcharges (Fast
-- mode, long prompts, 1-hour cache writes, US-only inference), so that costs
-- worked out from the dashboard's prices include them. NULL for rows from
-- older uploads and tools without surcharges: their token counts are used.
ALTER TABLE usage_daily ADD COLUMN priced_input REAL;
ALTER TABLE usage_daily ADD COLUMN priced_output REAL;
ALTER TABLE usage_daily ADD COLUMN priced_cache_write REAL;
ALTER TABLE usage_daily ADD COLUMN priced_cache_read REAL;
