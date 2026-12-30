"""Bootstrap with the trusted local adapter before adding application modules."""
import runpy
import sys
from pathlib import Path

if __name__ == '__main__':
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    import quietshift_tk  # noqa: F401

    entry = Path(sys.argv[1]).resolve(strict=True)
    sys.argv = [str(entry)]
    sys.path.insert(1, str(entry.parent))
    runpy.run_path(str(entry), run_name='__main__')
