"""Themes (family-hub themes design 2026-11-28): each person's from the hub, and the wall's, which a parent picks (the
wall has no login). None: the default, Aurora.

Revision ID: 0002
Revises: 0001
Create Date: 2026-11-28
"""

import sqlalchemy as sa
from alembic import op

revision = "0002"
down_revision = "0001"
branch_labels = None
depends_on = None


def upgrade() -> None:
    with op.batch_alter_table("people") as batch:
        batch.add_column(sa.Column("theme", sa.String(20), nullable=True))
    with op.batch_alter_table("settings") as batch:
        batch.add_column(sa.Column("wall_theme", sa.String(20), nullable=True))


def downgrade() -> None:
    with op.batch_alter_table("settings") as batch:
        batch.drop_column("wall_theme")
    with op.batch_alter_table("people") as batch:
        batch.drop_column("theme")
