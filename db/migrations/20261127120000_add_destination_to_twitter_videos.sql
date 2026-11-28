-- Where a finished video summary goes: 'rulinky' (a link to the served page, the
-- original behaviour) or 'articles' (an EPUB pushed to articles.chiq.me's inbox).
-- The latest submission of a video decides.
ALTER TABLE twitter_videos ADD COLUMN IF NOT EXISTS destination character varying DEFAULT 'rulinky' NOT NULL;
