class Dashcam < Formula
  desc "Records what AI coding agents do on your Mac"
  homepage "https://github.com/iSerganov/dashcam"
  url "@URL@"
  sha256 "@SHA256@"
  license "Apache-2.0"

  depends_on "go" => :build
  depends_on macos: :tahoe

  def install
    # Homebrew builds in a sandbox, and macOS does not allow Swift's own sandbox inside it.
    system "make", "bin", "app", "VERSION=v#{version}", "ARCHS=#{Hardware::CPU.arch}",
           "SWIFT_FLAGS=--disable-sandbox"
    libexec.install "bin/dashcam", "bin/dashcamd", "bin/Dashcam.app"
    bin.install_symlink libexec/"dashcam"
  end

  def caveats
    <<~EOS
      To start recording, and again after each upgrade, run:
        sudo dashcam install
      It copies the programs to where only root can change them, and shows how to allow
      dashcamd Full Disk Access. Until you run it, an earlier version keeps recording.

      Before you uninstall the formula, run:
        sudo dashcam uninstall
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/dashcam --version")
  end
end
