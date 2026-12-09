"""生成一个最小的、可被 AutoTokenizer 加载的 tokenizer 目录（离线冒烟用）。

真跑时 AG_MODEL_PATH 指向权重目录，里面的 tokenizer 由模型提供；冒烟没有权重，
就用这个自造的小词表——tool/dataset_generator.py 只需要一个能 encode 的 tokenizer，
不关心它是不是真模型的。
"""

import json
import os
import sys


def main(target: str) -> int:
    os.makedirs(target, exist_ok=True)

    # 极简 BPE：词表 = 单字符 + 少量合并，未知字符走 unk。
    alphabet = list("abcdefghijklmnopqrstuvwxyz") + list("0123456789")
    alphabet += [" ", ".", ",", "\n", "-", "_", "!", "?", "'", '"']
    vocab = {"<unk>": 0, "<s>": 1, "</s>": 2}
    for ch in alphabet:
        if ch not in vocab:
            vocab[ch] = len(vocab)
    # 补几个常见子词，让长度算出来更接近真实（不影响冒烟结论）
    for piece in ("the", "ing", "tion", "and"):
        if piece not in vocab:
            vocab[piece] = len(vocab)

    merges = []
    for piece in ("the", "ing", "tion", "and"):
        merges.append(" ".join(piece[:2]))

    tokenizer = {
        "version": "1.0",
        "truncation": None,
        "padding": None,
        "added_tokens": [
            {"id": 0, "content": "<unk>", "single_word": False, "lstrip": False,
             "rstrip": False, "normalized": False, "special": True},
            {"id": 1, "content": "<s>", "single_word": False, "lstrip": False,
             "rstrip": False, "normalized": False, "special": True},
            {"id": 2, "content": "</s>", "single_word": False, "lstrip": False,
             "rstrip": False, "normalized": False, "special": True},
        ],
        "normalizer": None,
        "pre_tokenizer": {"type": "Whitespace"},
        "post_processor": None,
        "decoder": None,
        "model": {
            "type": "WordLevel",
            "vocab": vocab,
            "unk_token": "<unk>",
        },
    }
    # WordLevel 不需要 merges；用 BPE 结构则要。这里选 WordLevel（最简单且够用）。
    with open(os.path.join(target, "tokenizer.json"), "w", encoding="utf-8") as handle:
        json.dump(tokenizer, handle, ensure_ascii=False, indent=2)

    config = {
        "model_max_length": 32768,
        "tokenizer_class": "PreTrainedTokenizerFast",
        "unk_token": "<unk>",
        "bos_token": "<s>",
        "eos_token": "</s>",
        "pad_token": "</s>",
    }
    with open(os.path.join(target, "tokenizer_config.json"), "w", encoding="utf-8") as handle:
        json.dump(config, handle, ensure_ascii=False, indent=2)

    with open(os.path.join(target, "special_tokens_map.json"), "w", encoding="utf-8") as handle:
        json.dump({"unk_token": "<unk>", "bos_token": "<s>", "eos_token": "</s>",
                   "pad_token": "</s>"}, handle, ensure_ascii=False, indent=2)

    print("wrote tokenizer to %s" % target)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
