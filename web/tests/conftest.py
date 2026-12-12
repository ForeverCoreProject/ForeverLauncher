"""Tests run without MySQL, SOAP or Kubernetes: every outside call is replaced by a fake."""
import os
import sys
from pathlib import Path

os.environ.setdefault('DB_PASSWORD', 'test')
os.environ.setdefault('SOAP_PASSWORD', 'test')
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
