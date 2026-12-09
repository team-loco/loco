import { expect, test } from "bun:test";

import { locoYamlSnippet } from "./bucket";

test("the loco.yaml snippet refers to every variable and copies no value", () => {
	expect(locoYamlSnippet("uploads")).toBe(`services:
  web:
    env:
      S3_ENDPOINT: \${{ uploads.S3_ENDPOINT }}
      S3_BUCKET: \${{ uploads.S3_BUCKET }}
      AWS_REGION: \${{ uploads.S3_REGION }}
      AWS_ACCESS_KEY_ID: \${{ uploads.S3_ACCESS_KEY_ID }}
      AWS_SECRET_ACCESS_KEY: \${{ uploads.S3_SECRET_ACCESS_KEY }}
`);
});
