#!/usr/bin/env python3
# =============================================================================
# parse_prefix_ratio 单测（issue #233）：裸百分数合法、超界/写错拒绝。
# 只 import generate_dataset 顶层的纯函数——transformers 是惰性 import，本机裸跑即可：
#   py -3.11 runners/aisbench-prefix/tests/test_repeat_rate.py
# 口径必须与 run.sh 拆组校验（check_repeat_rate）保持一致，两处同时改。
# =============================================================================
import os
import sys
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "tool"))
from generate_dataset import parse_prefix_ratio  # noqa: E402


class TestParsePrefixRatio(unittest.TestCase):
    def test_percent_suffix(self):
        self.assertEqual(parse_prefix_ratio("90%"), 0.9)
        self.assertEqual(parse_prefix_ratio("0%"), 0.0)
        self.assertEqual(parse_prefix_ratio("100%"), 1.0)
        self.assertEqual(parse_prefix_ratio(" 75% "), 0.75)   # 首尾空白容忍

    def test_bare_ratio(self):
        self.assertEqual(parse_prefix_ratio("0.9"), 0.9)
        self.assertEqual(parse_prefix_ratio("0.500"), 0.5)
        self.assertEqual(parse_prefix_ratio("0"), 0.0)
        self.assertEqual(parse_prefix_ratio("1"), 1.0)        # 1 仍是 100%，不是 1%

    def test_bare_percent_issue_233(self):
        # >1 的裸数只可能是百分数："90" -> 0.9（此前的报错现场）
        self.assertEqual(parse_prefix_ratio("90"), 0.9)
        self.assertEqual(parse_prefix_ratio("100"), 1.0)
        self.assertEqual(parse_prefix_ratio("90.5"), 0.905)
        self.assertEqual(parse_prefix_ratio(90), 0.9)          # JSON 数字同样接受

    def test_reject_out_of_range(self):
        for bad in ("150", "101", "-5", 0.9e9, "-0.1"):
            with self.assertRaises(ValueError, msg=repr(bad)):
                parse_prefix_ratio(bad)

    def test_reject_percent_out_of_range(self):
        # 带 % 的分支不做 >1 归一："900%" 必须原样拒绝（不能二次除 100 变 0.09）
        for bad in ("900%", "150%", "-5%"):
            with self.assertRaises(ValueError, msg=repr(bad)):
                parse_prefix_ratio(bad)

    def test_reject_garbage(self):
        for bad in ("abc", "", "9 0"):
            with self.assertRaises(ValueError, msg=repr(bad)):
                parse_prefix_ratio(bad)


if __name__ == "__main__":
    unittest.main(verbosity=2)
