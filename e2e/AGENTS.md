# end to end tests

## Documentation captures

Run `make screenshots-update` to regenerate `screenshots/frontend/` and
`screenshots/glasses/`. CI runs `make screenshots-check`, which fails when a
tracked image no longer matches the interface. Change frontend scenes in
[tests/gen-screenshots.spec.ts](tests/gen-screenshots.spec.ts) and their
inventory in [visual_screenshots.py](../scripts/visual_screenshots.py). Change
glasses cards in `TestGlassesScreenshots` in
[mcp_glasses_test.go](../backend/internal/server/mcp_glasses_test.go).

## Product tour video

`uv run --locked python scripts/tour_video.py <directory>` renders the tour
into a directory, such as the website's `public/videos`; add `--draft` for a
quick preview. Do not commit videos here. Change the story in
[tests/gen-tour.spec.ts](tests/gen-tour.spec.ts), and the camera, cursor, and
caption styling in [tour.ts](tour.ts).
