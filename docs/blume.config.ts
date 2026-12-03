import { defineConfig } from "blume";

// Every .md page under docs/ is part of the site, except internal material.
// Pages link to each other by site route ([configuration](/configuration)),
// never by .md path: see "Documentation site" in docs/development.md.
export default defineConfig({
  title: "onedeploy",
  description:
    "Rolls out artifacts to servers by product and environment: the product file, the release and state documents, the module protocol and the docker module with a rolling update.",
  logo: { image: { light: "/favicon.svg", alt: "onedeploy" } },
  deployment: {
    base: "/onedeploy",
    site: "https://alekzonder.github.io",
  },
  github: {
    owner: "alekzonder",
    repo: "onedeploy",
    dir: "docs",
  },
  content: {
    root: ".",
    exclude: ["superpowers/**", "node_modules/**", "dist/**", "**/_*", "**/.*"],
  },
  navigation: {
    sidebar: {
      display: "group",
    },
  },
});
