# NetState documentation site

Install Node.js 24 LTS, then run these commands from the repository root.

```sh
cd docs
npm ci
npm run dev
```

Open the local URL printed by Astro. For a static build with search, run `npm run build` and `npm run preview`. The generated site is in `dist/`.

Start with the [quickstart](src/content/docs/getting-started/quickstart.md) or see the [CLI reference](src/content/docs/reference/cli.md). Page sources live in `src/content/docs/`.
