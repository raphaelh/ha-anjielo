import js from "@eslint/js";
import globals from "globals";

export default [
  js.configs.recommended,
  {
    // Dashboard cards: ES modules run by the browser inside Home Assistant.
    files: ["custom_components/anjielo/www/**/*.js"],
    languageOptions: { sourceType: "module", globals: globals.browser },
  },
  {
    // Card tests: run by `node --test`.
    files: ["tests/js/**/*.mjs", "eslint.config.mjs"],
    languageOptions: { sourceType: "module", globals: { ...globals.node, ...globals.browser } },
  },
  {
    rules: {
      "no-unused-vars": ["error", { argsIgnorePattern: "^_", caughtErrorsIgnorePattern: "^_" }],
      eqeqeq: ["error", "smart"],
      "prefer-const": "error",
      "no-var": "error",
    },
  },
];
