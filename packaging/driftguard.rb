# Homebrew formula for DriftGuard (build-from-source; no external runtime deps).
# The release process fills `url` + `sha256` for each tagged version.
class Driftguard < Formula
  desc "Local-first IaC drift detection & resolution for Terraform and Terragrunt"
  homepage "https://github.com/dikshant-devops/DriftGaurd"
  url "https://github.com/dikshant-devops/DriftGaurd/archive/refs/tags/v0.1.0.tar.gz"
  sha256 "0000000000000000000000000000000000000000000000000000000000000000"
  license "Apache-2.0"
  head "https://github.com/dikshant-devops/DriftGaurd.git", branch: "master"

  depends_on "go" => :build

  def install
    ldflags = %W[
      -s -w
      -X driftguard/internal/cli.Version=#{version}
      -X driftguard/internal/cli.Commit=#{Utils.git_short_head || "none"}
      -X driftguard/internal/cli.Date=#{time.iso8601}
    ]
    system "go", "build", "-trimpath", "-ldflags", ldflags.join(" "), "-o", bin/"driftguard", "./cmd/driftguard"
  end

  test do
    assert_match "driftguard", shell_output("#{bin}/driftguard version")
  end
end
