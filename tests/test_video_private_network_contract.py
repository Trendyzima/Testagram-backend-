from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "deploy" / "self-hosted" / "docker-compose.yml"


def section(source: str, start: str, end: str) -> str:
    first = source.index(start)
    last = source.index(end, first + len(start))
    return source[first:last]


def main() -> None:
    source = COMPOSE.read_text(encoding="utf-8")
    postgres = section(source, "  postgres:\n", "  control-plane:\n")
    api = section(source, "  api:\n", "  admin-console:\n")
    caddy = section(source, "  caddy:\n", "  node-exporter:\n")
    networks = source.split("\nnetworks:\n", 1)[1]

    def aliases_for(network: str) -> list[str]:
        import re

        match = re.search(
            rf"(?ms)^      {re.escape(network)}:\\n((?:        .*\\n)*)",
            postgres,
        )
        assert match, f"PostgreSQL must be attached to the {network} network"
        alias_line = re.search(r"(?m)^        aliases: \\[(.*?)\\]$", match.group(1))
        assert alias_line, f"PostgreSQL must declare explicit aliases on {network}"
        return [item.strip() for item in alias_line.group(1).split(",")]

    assert aliases_for("platform") == ["postgres", "federation-db"], (
        "shared platform network must publish PostgreSQL and Federation DNS aliases"
    )
    assert aliases_for("video-private") == ["postgres"], (
        "private video network must publish only the PostgreSQL DNS alias"
    )
    assert "networks: [edge, data, monitoring, platform, egress, video-private]" in api, (
        "Backend API must join video-private for the private video proxy"
    )
    assert "networks: [edge, control-plane, platform]" in caddy, (
        "Caddy must retain Federation/platform connectivity"
    )
    assert "video-private" not in caddy, "Caddy must not reach the private video network"
    assert "video-private:\n    name: ${TESTAGRAM_VIDEO_NETWORK:-testagram-video-private}\n    internal: true" in networks, (
        "video-private must remain an internal-only Docker network"
    )
    print("Private video/PostgreSQL network topology: PASS")


if __name__ == "__main__":
    main()
