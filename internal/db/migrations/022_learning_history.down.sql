BEGIN;
DELETE FROM finding_analysis_runs;
DELETE FROM finding_reviews;
DROP TABLE finding_analysis_runs;
DROP TABLE finding_reviews;
COMMIT;
